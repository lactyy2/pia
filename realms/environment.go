package realms

import (
	"net/url"

	"github.com/lactyy2/pia/internal"
)

// Environment represents a service environment for Realms.
type Environment internal.ServiceEnvironment

// ServiceName returns the name of the Realms service. It is always 'legacyrealms-frontend'.
func (e *Environment) ServiceName() string {
	return "legacyrealms-frontend"
}

// DefaultEnvironment is the default Environment used by [NewClient].
// Please note that it is still recommended to resolve the environment from discovery.
var DefaultEnvironment = &Environment{
	ServiceURI: &url.URL{
		Scheme: "https",
		Host:   "bedrock.frontendlegacy.realms.minecraft-services.net",
	},
}
