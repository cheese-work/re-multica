package connectedapps

import "testing"

func TestCuratedAppsHaveNames(t *testing.T) {
	for _, app := range curatedApps {
		if app.Name == "" {
			t.Errorf("curated app %q has no name", app.Slug)
		}
	}
}

func TestAppLabel(t *testing.T) {
	for slug, want := range map[string]string{
		"posthog":        "PostHog",
		"GoogleCalendar": "Google Calendar",
		"hubspot":        "HubSpot",
		"some_app":       "Some App",
	} {
		if got := appLabel(slug); got != want {
			t.Errorf("appLabel(%q) = %q, want %q", slug, got, want)
		}
	}
}

func TestCuratedCatalogAllowsApify(t *testing.T) {
	catalog := Catalog{Mode: CatalogCurated}
	if !catalog.Allows("apify") {
		t.Fatal("curated catalog excludes Apify")
	}
	if app, ok := Curated("apify"); !ok || app.Scope != ScopeTeam {
		t.Fatalf("curated Apify must recommend team scope: %+v", app)
	}
	if catalog.Allows("unfeatured") || (Catalog{Mode: CatalogCustom}).Allows("apify") {
		t.Fatal("catalog allowed an app outside its selection")
	}
}
