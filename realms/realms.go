package realms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/df-mc/go-xsapi/v2"
	"github.com/lactyy2/pia/qos"
	"github.com/sandertv/gophertunnel/minecraft/protocol"
)

// New creates an API Client using the provided XBL client with the environment.
func (e *Environment) New(client *xsapi.Client) *Client {
	return &Client{
		env:    e,
		client: client,
	}
}

// Client is an instance of the realms api with a token.
type Client struct {
	env    *Environment
	client *xsapi.Client
}

var (
	ErrPlayerNotInRealm = errors.New("player not in realm")
	ErrRealmNotFound    = errors.New("realm not found")
)

// NewClient returns a new Client instance with the supplied token source for authentication.
// If httpClient is nil, http.DefaultClient will be used to request the realms api.
func NewClient(client *xsapi.Client) *Client {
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

// Error represents a JSON data returned from the service
// containing a detailed description of the error.
// It is returned by all methods implemented in Client
// when a service responds with a non-200 status code.
type Error struct {
	// Code indicates the error code.
	Code int `json:"errorCode"`
	// Message is the human-readable string describing the error.
	Message string `json:"errorMsg"`
	// Reason describes the reason of the error.
	Reason string `json:"reason"`
}

// Error returns a string representation of [Error].
func (e *Error) Error() string {
	s := fmt.Sprintf("realms: code %d", e.Code)
	if e.Message != "" {
		s += ": " + strconv.Quote(e.Message)
	}
	if e.Reason != "" {
		s += ": (" + e.Reason + ")"
	}
	return s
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
func (r *Realm) Address(ctx context.Context, pingResults ...qos.PingResult) (RealmAddress, error) {
	if r.client == nil {
		return RealmAddress{}, fmt.Errorf("realm client is nil")
	}
	return r.client.RealmAddress(ctx, r.ID, pingResults...)
}

// RealmAddress requests the address and protocol used to connect to a realm
// from the api, and waits for the realm to start if it is currently offline.
func (c *Client) RealmAddress(ctx context.Context, realmID int, pingResults ...qos.PingResult) (RealmAddress, error) {
	for {
		address, err := c.realmAddress(ctx, realmID, pingResults)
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
func (c *Client) realmAddress(ctx context.Context, realmID int, results []qos.PingResult) (RealmAddress, error) {
	buf := &bytes.Buffer{}
	if err := json.NewEncoder(buf).Encode(map[string]any{
		"joinIntention": "VANILLA", // TODO: Figure out what this means.
		"pingRegions":   results,
	}); err != nil {
		return RealmAddress{}, fmt.Errorf("encode request body: %w", err)
	}
	defer buf.Reset()

	requestURL := c.env.ServiceURI.JoinPath("worlds", strconv.Itoa(realmID), "join").String()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, buf)
	if err != nil {
		return RealmAddress{}, fmt.Errorf("make request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.do(req)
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
		retryAfter, err := time.ParseDuration(req.Header.Get("Retry-After"))
		if err != nil {
			// TODO: For debugging. Remove this later.
			slog.Error("error parsing duration", "input", req.Header.Get("Retry-After"), "err", err)
		}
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

// retryAfterError is returned when the server responds with a 'Retry-After' header.
// Callers can unwrap this using [errors.AsType] or [errors.As] to use the underlying
// [time.Duration] as sleep duration.
type retryAfterError time.Duration

// Error returns a string representation of [retryAfterError].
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
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1000))
	if err == nil && len(b) > 0 {
		// Create a buffer so it can be reported via the error message
		// when it cannot be decoded into an Error.
		dec := json.NewDecoder(bytes.NewReader(bytes.Clone(b)))
		dec.DisallowUnknownFields()

		var e *Error
		if err := dec.Decode(&e); err == nil && e != nil {
			b = nil
			return e
		}
	} else {
		return fmt.Errorf("%s %s: %s", resp.Request.Method, resp.Request.URL, resp.Status)
	}
	return fmt.Errorf("%s %s: %s (%s)", resp.Request.Method, resp.Request.URL, resp.Status, b)
}

// get sends an http get request to path with the right headers for the api set.
func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.env.ServiceURI.JoinPath(path).String(), nil)
	if err != nil {
		return nil, err
	}
	return c.do(req)
}

// do makes an HTTP request to the path with the same headers sent by the vanilla client.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", "libhttpclient/1.0.0.0")
	req.Header.Set("Client-Version", protocol.CurrentVersion)
	req.Header.Set("X-ClientPlatform", "Android")
	req.Header.Set("X-NetworkProtocolVersion", strconv.Itoa(protocol.CurrentProtocol))

	token, _, err := c.client.TokenAndSignature(req.Context(), &url.URL{
		Scheme: "https",
		Host:   "pocket.realms.minecraft.net",
	})
	if err != nil {
		return nil, fmt.Errorf("request token and signature: %w", err)
	}
	token.SetAuthHeader(req)

	return c.client.HTTPClient().Do(req)
}

// Join accepts an invitation for the Realm using the provided code.
func (c *Client) Join(ctx context.Context, inviteCode string) (Realm, error) {
	requestURL := c.env.ServiceURI.JoinPath(
		"/invites/v1/link/accept", inviteCode,
	).String()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, nil)
	if err != nil {
		return Realm{}, fmt.Errorf("make request: %w", err)
	}
	resp, err := c.do(req)
	if err != nil {
		return Realm{}, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		var realm Realm
		if err := json.NewDecoder(resp.Body).Decode(&realm); err != nil {
			return Realm{}, fmt.Errorf("decode response body: %w", err)
		}
		realm.client = c
		return realm, nil
	case http.StatusNotFound:
		return Realm{}, ErrRealmNotFound
	default:
		return Realm{}, unexpectedStatusCode(resp)
	}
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
