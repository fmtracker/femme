// Package profiles is how users present themselves: display names, avatars, banners and backgrounds.
package profiles

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/objects"
	"github.com/fmtracker/femme/internal/text"
)

// Picture is the avatar, the banner or the background of a profile, or the banner of an era, which is era- and its id.
type Picture string

// The pictures.
const (
	Avatar Picture = "avatar"
	Banner Picture = "banner"
	// Behind is what the whole profile stands on.
	Behind Picture = "background"
)

const maxName = 50

// CleanName returns the trimmed display name if it can be one.
func CleanName(raw string) (string, bool) { return text.CleanLine(raw, maxName) }

// Visualizer is what moves with the music in the widget.
type Visualizer string

// Names lists the visualizers.
func (Visualizer) Names() []string {
	return []string{"bars", "mirror", "blocks", "dots", "wave", "rings", "none"}
}

// Background is what is behind the widget.
type Background string

// Names lists the backgrounds.
func (Background) Names() []string { return []string{"moving", "still", "none"} }

// The countries of ISO 3166-1, and Kosovo, which has no code there but one that everybody uses.
var countries = strings.Fields(`
	AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ
	CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR
	GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP
	KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ
	NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW
	SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ
	UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS XK YE YT ZA ZM ZW`)

// Block is a part of a profile that its user can move, resize and leave out.
type Block string

// Names lists the blocks there are.
func (Block) Names() []string {
	return []string{
		"song", "shelf", "about", "shouts", "plays", "stats", "artists", "albums", "tracks", "clock",
		"genres", "countries", "year", "weekdays", "loved", "playlists", "eras", "emblem",
	}
}

// Width is how much of a row a block takes: all of it, three fifths, half or two fifths.
type Width string

// Names lists the widths there are.
func (Width) Names() []string { return []string{"full", "wide", "half", "narrow"} }

// Visibility is who sees a part of a profile.
type Visibility string

// The visibilities.
const (
	VisibleToEveryone Visibility = "everyone"
	VisibleToMe       Visibility = "me"
)

// Names lists who a part of a profile can show to.
func (Visibility) Names() []string { return []string{"everyone", "me"} }

// Placed is a block in its place. Without a visibility everyone sees it.
type Placed struct {
	Type       Block      `json:"type"`
	Width      Width      `json:"width"`
	Visibility Visibility `json:"visibility" femme:"optional"`
}

// Font is what a profile is written in: standard, serif, mono, or a font of Google Fonts by its name.
type Font string

// femme does not know which fonts Google has, only what their names are made of. Nothing in them can end a string of CSS.
var fontName = regexp.MustCompile(`^(standard|serif|mono|[A-Z0-9][A-Za-z0-9 ]{0,48}[A-Za-z0-9])$`)

// DecodeFrom refuses what cannot be a font.
func (f *Font) DecodeFrom(d *jsontext.Decoder) error {
	var name string
	if err := compat.Decode(d, &name); err != nil {
		return err
	}
	if !fontName.MatchString(name) {
		return compat.ErrJSON
	}
	*f = Font(name)
	return nil
}

// Corners is the shape of what has corners.
type Corners string

// Names lists the shapes there are.
func (Corners) Names() []string { return []string{"standard", "square", "round"} }

// Texture is what lies behind a profile.
type Texture string

// Names lists the textures there are.
func (Texture) Names() []string { return []string{"none", "dots", "lines", "grain"} }

// Cards is how the panels of a profile look.
type Cards string

// Names lists the styles there are.
func (Cards) Names() []string { return []string{"standard", "glass", "outline"} }

// Theme is how a profile looks but for its colour. There is nothing to choose but these and a font, so that every
// profile can be read.
type Theme struct {
	Font    Font    `json:"font"`
	Corners Corners `json:"corners"`
	Texture Texture `json:"texture"`
	Cards   Cards   `json:"cards"`
}

// StandardTheme is that of whoever has not chosen one.
var StandardTheme = Theme{Font: "standard", Corners: "standard", Texture: "none", Cards: "standard"}

// LayoutFor returns a stored layout as its user or anyone else may see it. Nil is the standard one.
func LayoutFor(stored []byte, owner bool) (*[]Placed, error) {
	if stored == nil {
		return nil, nil
	}
	var layout []Placed
	if err := json.Unmarshal(stored, &layout); err != nil {
		return nil, err
	}
	for i := range layout {
		layout[i].Visibility = cmp.Or(layout[i].Visibility, VisibleToEveryone)
	}
	if !owner {
		layout = slices.DeleteFunc(layout, func(block Placed) bool { return block.Visibility == VisibleToMe })
	}
	return &layout, nil
}

// IsCountry reports whether code is one of them.
func IsCountry(code string) bool { return slices.Contains(countries, code) }

// Outcome is what became of a picture.
type Outcome string

// The outcomes.
const (
	Stored      Outcome = "stored"
	NotImage    Outcome = "not_image"
	TooLarge    Outcome = "too_large"
	TooMany     Outcome = "too_many"
	Unavailable Outcome = "unavailable"
)

// Set sets the user's picture. The same image again keeps its address.
func Set(ctx context.Context, a *app.App, userID int64, picture Picture, image []byte) (Outcome, error) {
	values := a.Values()
	if len(image) > int(values.PictureBytes) {
		return TooLarge, nil
	}
	if objects.ImageType(image) == "" {
		return NotImage, nil
	}
	key := auth.NewKey()
	digest := objects.DigestOf(image)

	// No connection is held while waiting for a slot, or for the bucket.
	a.CoverSlots.Wait()
	defer a.CoverSlots.Post()
	if outcome, err := admit(ctx, a, userID, picture, digest[:], values.PicturesPerHour); outcome != "" || err != nil {
		return outcome, err
	}
	inRow, err := objects.Store(ctx, a, objects.ProfileImages, key, image)
	if err != nil {
		if objects.IsOutage(err) {
			return Unavailable, nil
		}
		return "", err
	}
	conn, err := a.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if err := q.ProfilesStorePicture(ctx, db.ProfilesStorePictureParams{UserID: userID, Kind: string(picture), Key: key, Image: inRow, Digest: digest[:]}); err != nil {
		return "", err
	}
	if inRow == nil {
		if err := objects.Claim(ctx, q, objects.ProfileImages, key); err != nil {
			return "", err
		}
	}
	return Stored, tx.Commit(ctx)
}

// admit returns the outcome when the picture need not or may not be stored.
func admit(ctx context.Context, a *app.App, userID int64, picture Picture, digest []byte, perHour uint32) (Outcome, error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	q := db.New(conn)
	same, err := q.ProfilesSamePicture(ctx, db.ProfilesSamePictureParams{UserID: userID, Kind: string(picture), Digest: digest})
	if err != nil {
		return "", err
	}
	if same {
		return Stored, nil
	}
	sent, err := auth.Hit(ctx, q, fmt.Sprintf("picture:%d", userID), 60*60)
	if err != nil {
		return "", err
	}
	if int64(sent) > int64(perHour) {
		return TooMany, nil
	}
	return "", nil
}
