package main

import (
	"strings"
	"testing"
)

func TestYAMLToJSONKeepsWhatWasWritten(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want string
	}{
		"words of the older boolean reading": {"a: no\nb: yes\nc: on\nd: off\ne: NO\nf: y\n", `{"a":"no","b":"yes","c":"on","d":"off","e":"NO","f":"y"}`},
		"booleans and null":                  {"a: true\nb: false\nc: null\nd: ~\n", `{"a":true,"b":false,"c":null,"d":null}`},
		"an unquoted date":                   {"id: 2026-01-15\nat: 2026-01-15T10:00:00Z\n", `{"at":"2026-01-15T10:00:00Z","id":"2026-01-15"}`},
		"numbers":                            {"a: 150\nb: 0.2\nc: -3\n", `{"a":150,"b":0.2,"c":-3}`},
		"a key that reads as a number":       {"200: ok\ntrue: yes\n", `{"200":"ok","true":"yes"}`},
		"nested maps and lists":              {"t:\n  x: [1, two]\n  y: {z: \"3\"}\n", `{"t":{"x":[1,"two"],"y":{"z":"3"}}}`},
		"a list at the root":                 {"- a\n- 1\n", `["a",1]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := yamlToJSON([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("yamlToJSON: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestYAMLToJSONRefusesWhatHasNoSingleJSONWriting(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want string
	}{
		"a duplicate key":                      {"a: 1\nb: 2\na: 3\n", `mapping key "a" already defined`},
		"a duplicate key in a nested map":      {"t:\n  x: 1\n  x: 2\n", `mapping key "x" already defined`},
		"a key written twice in two notations": {"1: a\n\"1\": b\n", "already defined"},
		"two documents":                        {"a: 1\n---\nb: 2\n", "more than one YAML document"},
		"an empty file":                        {"", "no YAML document"},
		"only a comment":                       {"# nothing\n", "no YAML document"},
		"a key that is a list":                 {"? [a, b]\n: c\n", "not a scalar"},
		"an infinite number":                   {"a: .inf\n", "cannot be written as JSON"},
		"text that is not YAML":                {"a:\n\tb: 1\n", "line 2"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := yamlToJSON([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("yamlToJSON returned %s, want an error", got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}
