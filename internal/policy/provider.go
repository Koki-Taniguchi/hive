package policy

// CanonicalProvider normalizes the existing long form of agy. An empty
// selection stays empty because it can also mean all providers in a query.
func CanonicalProvider(name string) string {
	if name == "antigravity" {
		return "agy"
	}
	return name
}
