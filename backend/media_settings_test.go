package main

import "testing"

func TestMediaSettingsValidationAndEstimate(t *testing.T) {
	m := Model{ID: "sd15", Kind: "photo", RAM: 8}
	a := defaultMedia(m)
	if e := a.validate(m); e != nil {
		t.Fatal(e)
	}
	b := a
	b.Width *= 2
	b.Height *= 2
	b.OutputWidth *= 2
	b.OutputHeight *= 2
	if e := b.validate(m); e != nil || b.estimate(m, true) <= a.estimate(m, true) {
		t.Fatal("size estimate", e)
	}
	b.OutputHeight += 8
	if b.validate(m) == nil {
		t.Fatal("distorted aspect accepted")
	}
	v := Model{ID: "motion", Kind: "video", RAM: 10}
	q := defaultMedia(v)
	q.Steps = 20
	if q.validate(v) == nil {
		t.Fatal("Lightning unsupported steps")
	}
}
