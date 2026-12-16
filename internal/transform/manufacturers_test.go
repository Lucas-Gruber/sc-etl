package transform

import "testing"

func TestNormalizeManufacturersUsesCodeFallbackName(t *testing.T) {
	t.Parallel()

	rows := []map[string]any{
		{
			"Code": "FTA",
			"Name": "",
		},
		{
			"Code": "NYX_A",
			"Name": "",
		},
	}

	manufacturers := normalizeManufacturers(rows)
	if len(manufacturers) != 2 {
		t.Fatalf("expected 2 manufacturers, got %d", len(manufacturers))
	}

	if manufacturers[0].Code != "FTA" || manufacturers[0].Name != "FTA" {
		t.Fatalf("expected FTA fallback name, got code=%q name=%q", manufacturers[0].Code, manufacturers[0].Name)
	}

	if manufacturers[1].Code != "NYX_A" || manufacturers[1].Name != "NYX A" {
		t.Fatalf("expected NYX_A fallback name, got code=%q name=%q", manufacturers[1].Code, manufacturers[1].Name)
	}
}
