package dnsprovider

// publishable are the providers the panel may publish records to; with the
// others it only reports whether the zone is in the account.
var publishable = map[string]bool{"namedot": true}

var displayNames = map[string]string{
	"cloudflare": "Cloudflare",
	"namedot":    "namedot",
}

// CanPublish tells whether the panel may publish records to the provider.
func CanPublish(name string) bool { return publishable[name] }

// DisplayName is the provider's name for people.
func DisplayName(name string) string {
	if d := displayNames[name]; d != "" {
		return d
	}
	return name
}

// FindPublisher returns the provider with the given Name() if the panel may
// publish records to it, else nil.
func FindPublisher(providers []Provider, name string) Provider {
	for _, p := range providers {
		if p.Name() == name && CanPublish(name) {
			return p
		}
	}
	return nil
}
