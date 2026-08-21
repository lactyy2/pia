package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"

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
	servers, err := rc.Realms(ctx)
	if err != nil {
		panic(fmt.Sprintf("error listing servers: %s", err))
	}
	if len(servers) == 0 {
		panic("no realms found")
	}
	server := servers[0]

	results, err := measureQoS(ctx, discovery)
	if err != nil {
		slog.Error("error pinging all regions, continuing with no QoS measurement", "error", err)
	}
	address, err := server.Address(ctx, results...)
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

func measureQoS(ctx context.Context, discovery *service.Discovery) ([]realms.PingResult, error) {
	qos := make(realms.QOSEnvironment)
	if err := discovery.Environment(qos); err != nil {
		return nil, fmt.Errorf("discover service environment for QoS measurement: %w", err)
	}
	return qos.PingRegions(ctx)
}
