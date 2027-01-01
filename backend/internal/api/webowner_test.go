package api

import (
	"encoding/json"
	"testing"
)

func TestWebOwnerBoundToBrowser(t *testing.T) {
	c := Caller{WebOwner: true, Source: SourceWeb, Scope: &Scope{Role: "full", All: true}}
	c.Kind = "web"
	if !c.IsOwner() {
		t.Fatal("verified browser owner missing")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var saved Caller
	if json.Unmarshal(raw, &saved) != nil || saved.IsOwner() || saved.WebOwner {
		t.Fatal("owner marker serialized")
	}
	if json.Unmarshal([]byte(`{"WebOwner":true,"owner":true}`), &saved) != nil || saved.WebOwner {
		t.Fatal("accepted a JSON owner marker")
	}
	for _, change := range []func(*Caller){
		func(x *Caller) { x.WebOwner = false },
		func(x *Caller) { x.Source = SourceMCP },
		func(x *Caller) { x.Kind = "child" },
		func(x *Caller) { x.Scope = nil },
		func(x *Caller) { x.Scope = &Scope{Role: "manage", All: true} },
		func(x *Caller) { x.Scope = &Scope{Role: "full", All: false} },
	} {
		x := c
		change(&x)
		if x.IsOwner() {
			t.Fatal("invalid source or scope accepted")
		}
	}
}
