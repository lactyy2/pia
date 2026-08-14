package realms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/df-mc/go-xsapi/v2"
	"github.com/sandertv/gophertunnel/minecraft/protocol"
)

func (e *Environment) New(client *xsapi.Client) *Client {
	return DefaultEnvironment.New(client)
}

// Client is an instance of the realms api with a token.
type Client struct {
	env    *Environment
	client *xsapi.Client
}

const (
	realmsBaseURL      = "https://bedrock.frontendlegacy.realms.minecraft-services.net"
	realmsRelyingParty = "https://pocket.realms.minecraft.net/"
)

var (
	ErrPlayerNotInRealm = errors.New("player not in realm")
	ErrRealmNotFound    = errors.New("realm not found")
)

// NewClient returns a new Client instance with the supplied token source for authentication.
// If httpClient is nil, http.DefaultClient will be used to request the realms api.
func NewClient(client *xsapi.Client, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return DefaultEnvironment.New(client)
}

// Player is a player in a Realm.
type Player struct {
	UUID       string `json:"uuid"`
	Name       string `json:"Name"`
	Operator   bool   `json:"operator"`
	Accepted   bool   `json:"accepted"`
	Online     bool   `json:"online"`
	Permission string `json:"permission"`
}

// Realm is the realm structure returned from the api.
type Realm struct {
	// ID is the unique id for this realm.
	ID int `json:"id"`
	// RemoteSubscriptionID is The subscription ID of the realm.
	RemoteSubscriptionID string `json:"remoteSubscriptionID"`
	// Owner is always an empty string.
	Owner string `json:"owner"`
	// OwnerUUID is the XboxUserID (XUID) of the owner.
	OwnerUUID string `json:"ownerUUID"`
	// Name is the name of the Realm.
	Name string `json:"name"`
	// MOTD is always an empty string.
	MOTD string `json:"motd"`
	// DefaultPermission is the default permission level of the Realm world.
	// one of ["MEMBER", "OPERATOR"]
	DefaultPermission string `json:"defaultPermission"`
	// State is the current state of the realm
	// one of: ["OPEN", "CLOSED"]
	State string `json:"state"`
	// DaysLeft is the days remaining before renewal of the Realm as an integer.
	// (always 0 for Realms where the current user is not the owner)
	DaysLeft int `json:"daysLeft"`
	// Expired is whether the Realm has expired as a trial or not.
	Expired bool `json:"expired"`
	// ExpiredTrial is whether the Realm has expired as a trial or not.
	ExpiredTrial bool `json:"expiredTrial"`
	// GracePeriod is whether the Realm is in its grace period after expiry or not.
	GracePeriod bool `json:"gracePeriod"`
	// WorldType is the world type of the currently loaded world.
	WorldType string `json:"worldType"`
	// Players is a list of the players currently online in the realm
	// NOTE: this is only sent when directly requesting a realm.
	Players []Player `json:"players"`
	// MaxPlayers is how many player slots this realm has.
	MaxPlayers int `json:"maxPlayers"`
	// MinigameName is always null
	MinigameName string `json:"minigameName"`
	// MinigameID is always null
	MinigameID string `json:"minigameId"`
	// MinigameImage is always null
	MinigameImage string `json:"minigameImage"`
	// ActiveSlot is unused, always 1
	ActiveSlot int `json:"activeSlot"`
	// Slots is unused, always null
	Slots []struct{} `json:"slots"`
	// Member is Unknown, always false. (even when member or owner)
	Member bool `json:"member"`
	// ClubID is the ID of the associated Xbox Live club as an integer.
	ClubID int64 `json:"clubId"`
	// SubscriptionRefreshStatus is Unknown, always null.
	SubscriptionRefreshStatus struct{} `json:"subscriptionRefreshStatus"`

	// client is the instance of Client that this belongs to.
	client *Client
}

// RealmAddress contains the address returned by the Realms join endpoint along
// with the signalling protocol used for connecting to it.
type RealmAddress struct {
	Address           string          `json:"address"`
	NetworkProtocol   NetworkProtocol `json:"networkProtocol"`
	PendingUpdate     bool            `json:"pendingUpdate"`
	SessionRegionData struct {
		RegionName     string `json:"regionName"`
		ServiceQuality int    `json:"serviceQuality"`
	} `json:"sessionRegionData"`
}

// Address requests the address and protocol used to connect to this realm.
// It will wait for the realm to start if it is currently offline.
func (r *Realm) Address(ctx context.Context) (RealmAddress, error) {
	if r.client == nil {
		return RealmAddress{}, fmt.Errorf("realm client is nil")
	}
	return r.client.RealmAddress(ctx, r.ID)
}

// RealmAddress requests the address and protocol used to connect to a realm
// from the api, and waits for the realm to start if it is currently offline.
func (c *Client) RealmAddress(ctx context.Context, realmID int) (RealmAddress, error) {
	for {
		address, err := c.realmAddress(ctx, realmID)
		if err != nil {
			if retryAfter, ok := errors.AsType[retryAfterError](err); ok {
				select {
				case <-time.After(time.Duration(retryAfter)):
					continue
				case <-ctx.Done():
					return RealmAddress{}, ctx.Err()
				}
			}
			return RealmAddress{}, err
		}
		return address, nil
	}
}

// realmAddress requests the address and protocol used to connect to a realm
// from the api, and waits for the realm to start if it is currently offline.
func (c *Client) realmAddress(ctx context.Context, realmID int) (RealmAddress, error) {
	buf := &bytes.Buffer{}
	if err := json.NewEncoder(buf).Encode(map[string]any{}); err != nil {
		return RealmAddress{}, fmt.Errorf("encode request body: %w", err)
	}
	requestURL := c.env.ServiceURI.JoinPath("worlds", strconv.Itoa(realmID), "join").String()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, buf)
	if err != nil {
		return RealmAddress{}, fmt.Errorf("make request: %w", err)
	}
	req.Header.Set("User-Agent", "libhttpclient/1.0.0.0")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Client-Version", protocol.CurrentVersion)

	resp, err := c.client.HTTPClient().Do(req)
	if err != nil {
		return RealmAddress{}, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		var address RealmAddress
		if err := json.NewDecoder(resp.Body).Decode(&address); err != nil {
			return RealmAddress{}, fmt.Errorf("decode response body: %w", err)
		}
		return address, nil
	case http.StatusServiceUnavailable:
		retryAfter, _ := time.ParseDuration(req.Header.Get("Retry-After"))
		if retryAfter == 0 {
			retryAfter = time.Second * 3
		}
		return RealmAddress{}, retryAfterError(retryAfter)
	case http.StatusNotFound:
		return RealmAddress{}, ErrRealmNotFound
	case http.StatusForbidden:
		return RealmAddress{}, ErrPlayerNotInRealm
	default:
		return RealmAddress{}, unexpectedStatusCode(resp)
	}
}

type retryAfterError time.Duration

func (e retryAfterError) Error() string {
	return fmt.Sprintf("realms: retry after in %s", time.Duration(e))
}

// OnlinePlayers gets all the players currently on this realm,
// Returns a 403 error if the current user is not the owner of the Realm.
func (r *Realm) OnlinePlayers(ctx context.Context) (players []Player, err error) {
	resp, err := r.client.get(ctx, fmt.Sprintf("/worlds/%d", r.ID))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		var result Realm
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return nil, fmt.Errorf("decode response body: %w", err)
		}
		return result.Players, nil
	case http.StatusForbidden:
		return nil, ErrPlayerNotInRealm
	case http.StatusNotFound:
		return nil, ErrRealmNotFound
	default:
		return nil, unexpectedStatusCode(resp)
	}
}

// unexpectedStatusCode returns an error describing an unexpected status code returned by the server.
func unexpectedStatusCode(resp *http.Response) error {
	return fmt.Errorf("%s %s: %s", resp.Request.Method, resp.Request.URL, resp.Status)
}

// get sends an http get request to path with the right headers for the api set.
func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realmsBaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "MCPE/UWP")
	req.Header.Set("Client-Version", protocol.CurrentVersion)

	token, _, err := c.client.TokenAndSignature(ctx, &url.URL{
		Scheme: "https",
		Host:   "pocket.realms.minecraft.net",
	})
	if err != nil {
		return nil, fmt.Errorf("request token and signature: %w", err)
	}
	token.SetAuthHeader(req)

	return c.client.HTTPClient().Do(req)
}

// Realm gets a realm by its invite code.
func (c *Client) Realm(ctx context.Context, code string) (Realm, error) {
	resp, err := c.get(ctx, fmt.Sprintf("/worlds/v1/link/%s", code))
	if err != nil {
		return Realm{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Realm{}, unexpectedStatusCode(resp)
	}

	var realm Realm
	if err := json.NewDecoder(resp.Body).Decode(&realm); err != nil {
		return Realm{}, fmt.Errorf("decode response body: %w", err)
	}
	realm.client = c
	return realm, nil
}

// Realms gets a list of all realms the token has access to.
func (c *Client) Realms(ctx context.Context) ([]Realm, error) {
	resp, err := c.get(ctx, "/worlds")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, unexpectedStatusCode(resp)
	}

	var result struct {
		Servers []Realm `json:"servers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode response body: %w", err)
	}
	realms := result.Servers
	for i := range realms {
		realms[i].client = c
	}
	return realms, nil
}
