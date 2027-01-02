package experiencecard

import "testing"

func TestCardRejectsCredentials(t *testing.T) {
	const commitURL = "https://github.com/example/repo/commit/14b53d0b12154f66f37f6d8727f943e297706d7b"
	fixture := func() Card {
		return Card{
			Kind: "approach", Tried: "Run the targeted test", Expected: "Test passes",
			Happened: "Test passed", Result: "works",
			AppliesTo: []Scope{{Kind: "repo", Value: "example/repo"}},
			Evidence:  []string{commitURL}, RecheckOn: "2027-02-01",
		}
	}
	if err := fixture().Validate(); err != nil {
		t.Fatalf("valid card with commit evidence rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Card)
	}{
		{"claim password", func(c *Card) { c.Happened = "password: fake-example-password" }},
		{"scope password", func(c *Card) { c.AppliesTo[0].Value = "password: fake-example-password" }},
		{"query token", func(c *Card) { c.Evidence[0] += "?token=fake-example-credential" }},
		{"query access token", func(c *Card) { c.Evidence[0] += "?access_token=fake-example-credential" }},
		{"query password", func(c *Card) { c.Evidence[0] += "?password=fake-example-credential" }},
		{"encoded query key", func(c *Card) { c.Evidence[0] += "?pass%77ord=fake-example-credential" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card := fixture()
			tc.mutate(&card)
			if err := card.Validate(); err == nil {
				t.Fatal("card with credentials was accepted")
			}
		})
	}
}
