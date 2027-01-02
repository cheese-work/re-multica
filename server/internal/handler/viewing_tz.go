package handler

// legacyTZAliases maps retired IANA link names to the zone they point at.
//
// resolveViewingTZ validates the viewer's zone with Go's time.LoadLocation and
// then hands the name to Postgres `AT TIME ZONE`. Browsers report CLDR ids,
// which keep the legacy spelling (`Asia/Saigon`, `Asia/Calcutta`, `Europe/Kiev`,
// ...). Go and Postgres can each read a system tzdata without the `backward`
// links (Debian 13 moved them to the optional tzdata-legacy package). An alias
// Postgres rejects makes dashboard and runtime usage queries fail (RC-225).
//
// Rewrite aliases before validation so only the canonical name has to exist
// in the installed zone catalogs. A link and its target carry the same rules.
// This includes legacy CLDR ids and zones IANA has since folded into another.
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
