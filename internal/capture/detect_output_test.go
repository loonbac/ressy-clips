package capture

import "testing"

func TestLandscapeOutputPicksHorizontalOverPortrait(t *testing.T) {
	data := []byte(`{
		"HDMI-A-2": {"logical": {"width": 1080, "height": 1920}},
		"DP-2": {"logical": {"width": 1920, "height": 1080}}
	}`)
	got, err := landscapeOutput(data)
	if err != nil {
		t.Fatal(err)
	}
	if got != "DP-2" {
		t.Fatalf("salida = %q, quiero DP-2", got)
	}
}

func TestLandscapeOutputPrefersLargest(t *testing.T) {
	data := []byte(`{
		"DP-1": {"logical": {"width": 1280, "height": 720}},
		"DP-2": {"logical": {"width": 1920, "height": 1080}}
	}`)
	got, err := landscapeOutput(data)
	if err != nil {
		t.Fatal(err)
	}
	if got != "DP-2" {
		t.Fatalf("salida = %q, quiero la mayor (DP-2)", got)
	}
}

func TestLandscapeOutputNone(t *testing.T) {
	data := []byte(`{"HDMI-A-2": {"logical": {"width": 1080, "height": 1920}}}`)
	if _, err := landscapeOutput(data); err == nil {
		t.Fatal("sin landscape debe dar error")
	}
}
