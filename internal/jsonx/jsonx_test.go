package jsonx

import "testing"

func TestExtract(t *testing.T) {
	var v struct {
		A string `json:"a"`
		B []int  `json:"b"`
	}
	in := "Sure! Here you go:\n```json\n{\"a\": \"x}y\\\"z\", \"b\": [1,2]}\n```\nthanks"
	if err := Extract(in, &v); err != nil {
		t.Fatal(err)
	}
	if v.A != "x}y\"z" || len(v.B) != 2 {
		t.Fatalf("got %+v", v)
	}
	var arr []map[string]any
	if err := Extract("[{\"k\":1}]", &arr); err != nil || len(arr) != 1 {
		t.Fatalf("array: %v %v", arr, err)
	}
	if err := Extract("no json here", &v); err == nil {
		t.Fatal("expected error")
	}
}
