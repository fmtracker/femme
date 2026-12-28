package main

import "testing"

func TestParseCommandAcceptsExactlyOneKnownCommand(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want command
	}{
		{[]string{"serve"}, command{name: "serve"}},
		{[]string{"migrate"}, command{name: "migrate"}},
		{[]string{"worker"}, command{name: "worker"}},
		{[]string{"split", "12"}, command{name: "split", artistID: 12}},
		{[]string{"admin", "ada"}, command{name: "admin", username: "ada"}},
	} {
		if got, ok := parseCommand(tt.args); !ok || got != tt.want {
			t.Errorf("%q = %+v, %t", tt.args, got, ok)
		}
	}
	for _, args := range [][]string{{"split"}, {"split", "x"}, {"serve", "12"}, {"admin"}, {"admin", "no spaces"}, {}, {"Serve"}, {"serve", "migrate"}} {
		if got, ok := parseCommand(args); ok {
			t.Errorf("%q = %+v", args, got)
		}
	}
}
