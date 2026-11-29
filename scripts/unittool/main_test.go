package main

import (
	"bytes"
	"strings"
	"testing"
)

const unit = `{"unit_version":"zl-unit/3","unit_id":"x","module":{"ir_version":"zl-ir/3","types":[
 {"name":"user","relations":[]},
 {"name":"team","relations":[]},
 {"name":"doc","relations":[{"name":"parent","allowed":[{"type":"team"}],"expr":{"op":"this"}},
  {"name":"viewer","allowed":[],"expr":{"op":"arrow","tupleset":"parent","relation":"viewer"}}]}]},
 "tuples":[{"object":{"type":"doc","id":"d"},"relation":"parent","subject":{"type":"user","id":"u"}}],"opseq":[]}`

func TestRun(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"inspect"}, strings.NewReader(unit), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"features":["arrow_target_partial"]`) || !strings.Contains(out.String(), "not in allowed") {
		t.Fatalf("inspect: %s", out.String())
	}
	out.Reset()
	if err := run([]string{"unitid"}, strings.NewReader(unit), &out); err != nil || !strings.HasPrefix(out.String(), `{"unit_id":"u_`) {
		t.Fatalf("unitid: %s %v", out.String(), err)
	}
	for _, args := range [][]string{nil, {"nope"}} {
		if err := run(args, strings.NewReader(unit), &out); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	if err := run([]string{"inspect"}, strings.NewReader("{"), &out); err == nil {
		t.Fatal("bad JSON accepted")
	}
	if err := run([]string{"unitid"}, strings.NewReader("[1]"), &out); err == nil {
		t.Fatal("non-object accepted")
	}
}
