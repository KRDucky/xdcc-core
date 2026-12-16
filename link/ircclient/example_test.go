// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient_test

import (
	"context"
	"fmt"
	"log"

	xdcc "github.com/KRDucky/xdcc-core"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/link/ircclient"
	"github.com/KRDucky/xdcc-core/proto"
)

// A minimal download with the built-in client: one link pair, the
// library's Client on one end and the IRC client on the other.
func Example() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lib, host := link.New(link.LinkConfig{})
	client, err := xdcc.NewClient(ctx, xdcc.Config{
		Link:        lib,
		Network:     "example",
		DownloadDir: "/srv/downloads",
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Shutdown(context.Background(), xdcc.ShutdownGraceful)

	irc, err := ircclient.New(ircclient.Config{
		Server:   "irc.example.net:6697", // TLS, verified against the system roots
		Nick:     "fetcher",
		Channels: []ircclient.Channel{{Name: "#packs"}},
	}, host)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		if err := irc.Run(ctx); err != nil {
			log.Print(err) // a fatal error, such as a refused certificate
		}
	}()

	bot, err := proto.ParseBotNick([]byte("SomeBot"))
	if err != nil {
		log.Fatal(err)
	}
	// The request waits for the IRC client's first LinkReady.
	tr, err := client.Request(ctx, xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		log.Fatal(err)
	}
	outcome, err := tr.Wait(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(outcome.Kind)
}
