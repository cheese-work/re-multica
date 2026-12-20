package handler

// legacyTZAliases maps retired IANA link names to the zone they point at.
//
// resolveViewingTZ validates the viewer's zone with Go's time.LoadLocation and
// then hands the name to Postgres `AT TIME ZONE`. The two do not share a zone
// catalog: browsers report CLDR ids, which keep the legacy spelling
// (`Asia/Saigon`, `Asia/Calcutta`, `Europe/Kiev`, ...), Go resolves those
// through the tzdata `backward` links, but a Postgres that reads a system
// tzdata packaged without those links (Debian 13 moved them to the optional
// tzdata-legacy package) rejects them. Every date-bucketed dashboard and
// runtime usage query then fails with `time zone "..." not recognized`
// (RC-225), and the page renders as if there were no usage at all.
//
// Rewriting to the canonical name is lossless (a link and its target carry the
// same rules) and works on every Postgres, old or new. The list is the set of
// CLDR ids that differ from IANA's canonical names plus the zones IANA has
// since folded into another (Uzhgorod, Zaporozhye, Choibalsan, Enderbury).
var legacyTZAliases = map[string]string{
	"Africa/Asmera":        "Africa/Asmara",
	"America/Buenos_Aires": "America/Argentina/Buenos_Aires",
	"America/Catamarca":    "America/Argentina/Catamarca",
	"America/Cordoba":      "America/Argentina/Cordoba",
	"America/Godthab":      "America/Nuuk",
	"America/Indianapolis": "America/Indiana/Indianapolis",
	"America/Jujuy":        "America/Argentina/Jujuy",
	"America/Louisville":   "America/Kentucky/Louisville",
	"America/Mendoza":      "America/Argentina/Mendoza",
	"Asia/Calcutta":        "Asia/Kolkata",
	"Asia/Choibalsan":      "Asia/Ulaanbaatar",
	"Asia/Katmandu":        "Asia/Kathmandu",
	"Asia/Rangoon":         "Asia/Yangon",
	"Asia/Saigon":          "Asia/Ho_Chi_Minh",
	"Atlantic/Faeroe":      "Atlantic/Faroe",
	"Europe/Kiev":          "Europe/Kyiv",
	"Europe/Uzhgorod":      "Europe/Kyiv",
	"Europe/Zaporozhye":    "Europe/Kyiv",
	"Pacific/Enderbury":    "Pacific/Kanton",
	"Pacific/Ponape":       "Pacific/Pohnpei",
	"Pacific/Truk":         "Pacific/Chuuk",
}

// canonicalViewingTZ returns the canonical name for a legacy zone alias, or
// the name unchanged.
func canonicalViewingTZ(name string) string {
	if canonical, ok := legacyTZAliases[name]; ok {
		return canonical
	}
	return name
}
