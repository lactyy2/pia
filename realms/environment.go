package realms

import (
	"net/http"
	"net/url"

	"github.com/lactyy2/pia/internal"
)

type Environment struct {
	internal.ServiceEnvironment
	HTTPClient *http.Client `json:"-"`
}

func (e *Environment) ServiceName() string {
	return "legacyrealms-frontend"
}

var DefaultEnvironment = &Environment{
	ServiceEnvironment: internal.ServiceEnvironment{
		ServiceURI: &url.URL{
			Scheme: "https",
			Host:   "bedrock.frontendlegacy.realms.minecraft-services.net",
		},
	},
}
