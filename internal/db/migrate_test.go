package db_test

import (
	"errors"
	"maps"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/db"
)

// releasedByZig is schema_migrations as the Zig version left it in the production database. Another
// name or checksum here means that femme would refuse to start on that database.
const releasedByZig = `1 accounts f1fed36f93ecf309533b680b93f5428a489ff48077ca25fa7eebe1804fa8d381
2 catalog 4d3cc7bf90d3206b845821067e7ab5a0320d8553a6bf5b605e7a3bf1ec12672c
3 scrobbles 1fb7869df9c2d6dd67ece6c606bc5a605cce92dd26d7ed3c1118f64e9c5b26fb
4 lastfm 00b2df35fcd3fbd0007da4ea7ed36e1d9e437b84ec3f8cd3a90722197ebfc9a8
5 genres 5002c1e611640b27d97764f0f84025e3aa00f2a5c700bad5da440e8c6dbd67ed
6 taste a6aac170b066c5f581d3057bd29c84a791d008cd2459a4f88d49fe0e7f40afd1
7 apps 7538a14e420687c23aae99f08f25c4119f8efde53b976e14e9e0b892f19517d8
8 lookups 0aeab4e64824a9375b8e4243f827501c77b324aec015c9a99f871a3a9a2ff1f4
9 loves 385e00fb8a2571e8fd8ae4a5095cdc1f448cb8e5c62bdae4a97fcba23b84ee47
10 search 502faef9a1d8d510f46fa01c4d61c11ddc21f24c15d87895705cfffb7dc4d4d6
11 covers 0a478c2ae4655375e236818d08733c63c15a0e15435997a5fc8980945cb5ad19
12 history 7292958ca8336b5020e7f106c5998ee1e6b51430ed752f0656b09bb9735693e5
13 redirects e58ef6a4d5ce5a8ba08d16b350f4fb457f45f405764f5d77a5a385ec2bad4431
14 charts 795b0956fa2288697f41c85c6b48d78c9f3307419889938e17dd76e68315b220
15 track_lengths c9f363c185bba940f8d8a5c53d2c606a7e946cd5ba7f72429626d7558b67b2ef
16 profiles 661878b821ce0d8122ddcbf18ecc40086f58e573ceb6d77ec35fefe95ed29e8f
17 buckets 766beb24efe475a25b42c1830dd68a819069471b520ef68248bb61eb2196c206
18 social 61a8c59e8f9268038cc56cabab6026f5baf1cb572e77e4ad1a80cca82edda6d8
19 accent 1f9778bf3d0ecd5d28110c025cd9a0d8b5cdde53b8c9f2589564551a24c5e9db
20 connections 1e2efc1cdb71c0f7805a9e95eca7e23a2e8fb91e02a5990a77548b512e46bcb6
21 country_widget_admins 985e1842291e00036f98519da05581636752e660239c6b437273996fce078542
22 last_ended 4d25bf9fe405adc4404a4a4ba44023f61d7157878f2f13d4cbc1216900e24f64
23 visualizers 26ea05d9a3f8949e6d030ec282be7296babd2cfa767ebda3ae90b27f75dbc431
24 dashboard 410591e320af8e859b1ef6c3bc73bcf5bcc551899314dcbba0ba96b8808a905c`

func TestMigrationsAreThoseThatTheZigVersionApplied(t *testing.T) {
	t.Parallel()
	a := apptest.Start(t, nil) // applies all of them
	var applied string
	err := a.Pool.QueryRow(t.Context(), `select string_agg(concat_ws(' ', version, name, encode(checksum, 'hex')), e'\n' order by version)
		from schema_migrations where version <= 24`).Scan(&applied)
	if err != nil {
		t.Fatal(err)
	}
	if applied != releasedByZig {
		t.Errorf("a database of the Zig version has other migrations:\n%s", applied)
	}
}

func migration(sql string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("-- +goose Up\n" + sql + ";\n")}
}

var steps = fstest.MapFS{
	"0001_one.sql": migration("create table one (id int); insert into one values (1)"),
	"0002_two.sql": migration("create table two (id int)"),
}

// empty is an App whose database has nothing in it, not even the record of migrations.
func empty(t *testing.T) *apptest.App {
	t.Helper()
	t.Parallel()
	a := apptest.Start(t, nil)
	a.Exec("drop schema public cascade")
	a.Exec("create schema public")
	return a
}

func wantError(t *testing.T, want, got error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMigratingTwiceAppliesEachFileOnce(t *testing.T) {
	a := empty(t)
	ctx := t.Context()

	wantError(t, db.ErrSchemaOutOfDate, db.CheckSchema(ctx, a.Pool, steps))
	wantError(t, nil, db.Migrate(ctx, a.Pool, fstest.MapFS{"0001_one.sql": steps["0001_one.sql"]}))
	wantError(t, db.ErrSchemaOutOfDate, db.CheckSchema(ctx, a.Pool, steps))
	wantError(t, nil, db.Migrate(ctx, a.Pool, steps))
	wantError(t, nil, db.Migrate(ctx, a.Pool, steps))
	wantError(t, nil, db.CheckSchema(ctx, a.Pool, steps))

	a.Expect(1, "select count(*) from one")
	a.Expect(2, "select count(*) from schema_migrations")
}

func TestTwoProcessesMigratingAtOnceBothSucceedAndApplyEachFileOnce(t *testing.T) {
	a := empty(t)
	var pools [2]*pgxpool.Pool
	for i := range pools {
		pool, err := app.Open(t.Context(), a.Config.DatabaseURL, 2)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		pools[i] = pool
	}

	var failures [2]error
	var both sync.WaitGroup
	for i, pool := range pools {
		both.Go(func() { failures[i] = db.Migrate(t.Context(), pool, steps) })
	}
	both.Wait()
	wantError(t, nil, failures[0])
	wantError(t, nil, failures[1])
	a.Expect(1, "select count(*) from one")
}

func TestAProcessThatWaitsToMigrateLetsAnIndexBeBuiltConcurrently(t *testing.T) {
	a := empty(t)
	wantError(t, nil, db.Migrate(t.Context(), a.Pool, steps))
	files := maps.Clone(steps)
	files["0003_index.sql"] = &fstest.MapFile{Data: []byte("-- +goose NO TRANSACTION\n-- +goose Up\nselect pg_sleep(0.3);\ncreate index concurrently one_id on one (id);\n")}

	var failures [2]error
	var both sync.WaitGroup
	for i := range failures {
		both.Go(func() { failures[i] = db.Migrate(t.Context(), a.Pool, files) })
	}
	both.Wait()
	wantError(t, nil, failures[0])
	wantError(t, nil, failures[1])
	a.Expect(3, "select count(*) from schema_migrations")
}

func TestAnAppliedMigrationThatChangedIsRefused(t *testing.T) {
	a := empty(t)
	wantError(t, nil, db.Migrate(t.Context(), a.Pool, steps))
	changed := fstest.MapFS{"0001_one.sql": migration("create table one (id bigint)")}
	wantError(t, db.ErrMigrationChanged, db.Migrate(t.Context(), a.Pool, changed))
}
