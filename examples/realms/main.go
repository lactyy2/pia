package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"

	"github.com/df-mc/go-playfab/v2"
	"github.com/df-mc/go-xsapi/v2"
	"github.com/lactyy2/pia/realms"
	"github.com/lactyy2/pia/signaling"
	"github.com/lactyy2/pia/signaling/messaging"
	"github.com/sandertv/gophertunnel/minecraft"
	"github.com/sandertv/gophertunnel/minecraft/auth"
	"github.com/sandertv/gophertunnel/minecraft/protocol/packet"
	"github.com/sandertv/gophertunnel/minecraft/service"
)

var (
	realmID    = flag.Int("realm-id", 0, "Realm ID to join.")
	inviteCode = flag.String("invite-code", "", "Invitation code/realms.gg link to accept.")
	enableQoS  = flag.Bool("qos", true, "Enable QoS (Quality of Service) measurement.")
)

func init() {
	flag.Parse()
}

// main demonstrates a client connecting to a Realm server.
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Kill, os.Interrupt)
	defer cancel()

	var cfg xsapi.ClientConfig
	client, err := cfg.New(ctx, auth.AndroidConfig.New(auth.RefreshTokenSource(nil), nil))
	if err != nil {
		panic(fmt.Sprintf("error logging in to Xbox Live: %s", err))
	}
	defer client.Close()

	discovery, err := service.Default(ctx)
	if err != nil {
		panic(fmt.Sprintf("error discovering service endpoints: %s", err))
	}
	authEnv := new(service.AuthorizationEnvironment)
	if err := discovery.Environment(authEnv); err != nil {
		panic(fmt.Sprintf("error discovering service environment for auth: %s", err))
	}

	pfc, err := playfab.LoginWithXbox(ctx, authEnv.PlayFabTitleID, client, playfab.ClientConfig{
		CreateAccount: true,
	})
	if err != nil {
		panic(fmt.Sprintf("error logging in to PlayFab using Xbox Live account: %s", err))
	}
	defer pfc.Close()

	src := authEnv.TokenSource(pfc, service.TokenConfig{})

	rc := realms.DefaultEnvironment.New(client)
	var server realms.Realm
	if *inviteCode != "" {
		server, err = rc.Join(ctx, *inviteCode)
		if err != nil {
			panic(fmt.Sprintf("error accepting invite: %s", err))
		}
		slog.Info("accepted invite for a realm", "code", *inviteCode)
	} else {
		servers, err := rc.Realms(ctx)
		if err != nil {
			panic(fmt.Sprintf("error listing servers: %s", err))
		}
		if len(servers) == 0 {
			panic("no realms found")
		}
		if *realmID != 0 {
			index := slices.IndexFunc(servers, func(realm realms.Realm) bool {
				return realm.ID == *realmID
			})
			if index > 0 {
				panic(fmt.Sprintf("no realm found for ID %d", *realmID))
			}
			server = servers[index]
			slog.Info("using realm specified in --realm-id")
		} else {
			slog.Info("using first realm found in the list")
			server = servers[0]
		}
	}
	if server.State != "OPEN" {
		slog.Warn("realm might not be joinable", "state", server.State)
	}
	slog.Info("joining realm...", "id", server.ID, "ownerID", server.Owner, "state", server.State)

	var pingResults []realms.PingResult
	if *enableQoS {
		pingResults, err = realms.PingRegions(ctx)
		if err != nil {
			slog.Error("error pinging all regions, continuing with no QoS measurement", "error", err)
		}
	}
	address, err := server.Address(ctx, pingResults...)
	if err != nil {
		panic(fmt.Sprintf("error retrieving address for joining realm: %s", err))
	}

	var network minecraft.Network
	switch address.NetworkProtocol {
	case realms.NetworkProtocolDefault:
		network = minecraft.RakNet{}
	case realms.NetworkProtocolNetherNet:
		s, err := signaling.Dialer{}.DialContext(ctx, src)
		if err != nil {
			panic(err)
		}
		defer s.Close()
		network = minecraft.NetherNet{Signaling: s}
	case realms.NetworkProtocolNetherNetJSONRPC:
		s, err := messaging.Dialer{}.DialContext(ctx, src)
		if err != nil {
			panic(err)
		}
		defer s.Close()
		network = minecraft.NetherNet{Signaling: s}
	default:
		panic(fmt.Sprintf("invalid network protocol: %q", address.NetworkProtocol))
	}

	slog.Info("connecting to Realm...", "networkProtocol", address.NetworkProtocol, "address", address.Address)

	conn, err := minecraft.Dialer{
		XBLClient:     client,
		PlayFabClient: pfc,
	}.DialContextNetwork(ctx, network, address.Address)
	if err != nil {
		panic(fmt.Sprintf("error connecting to realm: %s", err))
	}
	defer conn.Close()

	slog.Info("connected")

	for {
		pk, err := conn.ReadPacket()
		if err != nil {
			if disconnect, ok := errors.AsType[minecraft.DisconnectError](err); ok {
				slog.Info("disconnected", "message", disconnect.Error())
				return
			}
			slog.Info("disconnected", "lastErr", err)
			return
		}
		switch pk := pk.(type) {
		case *packet.Text:
			slog.Info(pk.Message)
		}
	}
}
