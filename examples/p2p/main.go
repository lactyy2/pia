package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"time"

	"github.com/df-mc/go-playfab/v2"
	"github.com/df-mc/go-xsapi/v2"
	"github.com/lactyy2/pia"
	"github.com/lactyy2/pia/signaling/messaging"
	"github.com/sandertv/gophertunnel/minecraft"
	"github.com/sandertv/gophertunnel/minecraft/auth"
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

	pc := pia.NewClient(client)
	worlds, err := pc.Worlds(ctx)
	if err != nil {
		panic(fmt.Sprintf("error listing worlds: %s", err))
	}
	if len(worlds) == 0 {
		panic("no worlds found")
	}
	world := worlds[0]

	log := slog.With(slog.Group("world",
		"handleID", world.HandleID(),
		"worldName", world.WorldName,
		"hostName", world.HostName,
	))

	log.Info("joining multiplayer session...", "tip", "send an interrupt signal (Ctrl+C) to abort")
	session, err := world.Join(ctx)
	if err != nil {
		panic(fmt.Sprintf("error joining multiplayer session: %s", err))
	}
	defer session.Close()

	if session.Connection().Type != pia.ConnectionTypeSignalingOverJSONRPC {
		panic(fmt.Sprintf("unsupported connection type: %d", session.Connection().Type))
	}
	signaling, err := messaging.Dialer{}.DialContext(ctx, src)
	if err != nil {
		panic(fmt.Sprintf("error connecting to messaging service: %s", err))
	}
	defer signaling.Close()

	log.Info("connecting to world...", "tip", "send an interrupt signal (Ctrl+C) to abort")
	conn, err := minecraft.Dialer{
		XBLClient:     client,
		PlayFabClient: pfc,
	}.DialContextNetwork(ctx, minecraft.NetherNet{
		Signaling: signaling,
	}, session.Connection().Address())
	if err != nil {
		panic(fmt.Sprintf("error connecting to world: %s", err))
	}
	defer conn.Close()

	log = log.With(slog.Group("conn",
		"localAddr", conn.LocalAddr(),
		"remoteAddr", conn.RemoteAddr(),
		"pmid", session.Connection().PlayerMessagingID,
	))
	log.Info("connected", "tip", "send an interrupt signal (Ctrl+C) to disconnect")

	if err := conn.DoSpawnContext(ctx); err != nil {
		panic(fmt.Sprintf("error spawning: %s", err))
	}

	timer := time.NewTimer(time.Minute)
	defer timer.Stop()

	go func() {
		select {
		case <-timer.C:
		case <-ctx.Done():
			if err := conn.Close(); err != nil {
				log.Error("error closing connection", "error", err)
			}
		case <-conn.Context().Done():
			return
		}
	}()

	for {
		pk, err := conn.ReadPacket()
		if err != nil {
			return
		}
		_ = pk
	}
}
