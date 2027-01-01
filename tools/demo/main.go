// SPDX-License-Identifier: GPL-3.0-or-later

// Command demo runs the app against the simulated IRC server and bots, in a
// temporary folder, to try the UI or an API client without an IRC network:
//
//	go run ./tools/demo
//
// It is not part of the app: it accepts bots on loopback addresses.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"

	"github.com/KRDucky/xdcc-core/internal/api"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/internal/downloads"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/webui"
	"github.com/KRDucky/xdcc-core/policy"
)

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}
	return v
}

func main() {
	addr := flag.String("listen", "127.0.0.1:5510", "address of the web UI")
	flag.Parse()
	dir := must(os.MkdirTemp("", "xdcc-demo-"))
	defer os.RemoveAll(dir)

	irc := must(sim.NewServer(sim.ServerConfig{}))
	defer irc.Close()
	mib := uint64(1 << 20)
	for i, b := range []sim.BotConfig{
		{Nick: "Demo|Fast", Slots: 2, Packs: []sim.Pack{
			{Number: 1, Name: "Sample.Series.S01E01.1080p.mkv", Content: sim.Seeded(1, 24*mib)},
			{Number: 2, Name: "Sample.Series.S01E02.1080p.mkv", Content: sim.Seeded(2, 31*mib)}},
			Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 64 << 10, Delay: 20 * time.Millisecond}}},
		{Nick: "Demo|Slow", Slots: 1, Packs: []sim.Pack{
			{Number: 7, Name: "Sample.Film.2026.2160p.mkv", Content: sim.Seeded(3, 400*mib)},
			{Number: 8, Name: "Sample.Film.Two.2025.1080p.mkv", Content: sim.Seeded(4, 90*mib)}},
			Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 32 << 10, Delay: 25 * time.Millisecond}}},
		{Nick: "Demo|Broken", Slots: 1, Packs: []sim.Pack{
			{Number: 1, Name: "Sample.Interrupted.mkv", Content: sim.Seeded(5, 20*mib)}},
			Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 5 * mib, Attempt: 1}}},
	} {
		b.Profile, b.Channels, b.Seed = sim.IrofferLike, []string{"#demo"}, uint64(i)
		defer must(sim.NewBot(irc, b)).Stop()
	}

	loopback := must(policy.NewIPPrefix(netip.MustParseAddr("127.0.0.0"), 8))
	db := must(database.Open(filepath.Join(dir, "demo.db")))
	defer db.Close()
	lg := slog.New(slog.NewTextHandler(os.Stderr, nil))
	m := must(downloads.New(db, downloads.Config{Log: lg, IncompleteDir: filepath.Join(dir, "incomplete"), CompleteDir: filepath.Join(dir, "complete"),
		NetPolicy: must(policy.NewNetPolicy(policy.NetPolicyConfig{Allow: []policy.IPPrefix{loopback}}))}))
	host, port, _ := net.SplitHostPort(irc.Addr())
	must(m.SaveNetwork(database.Network{Name: "Demo", Host: host, Port: must(strconv.Atoi(port)), Nick: "demo-user", Enabled: true,
		Channels: []database.Channel{{Name: "#demo"}}}))
	for _, c := range []string{"Anime", "Movies"} {
		must(m.SaveCategory(database.Category{Name: c}))
	}

	s := must(api.New(db, m, lg, "demo", nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	srv := &http.Server{Addr: *addr, Handler: s.Handler(webui.Handler()), ReadHeaderTimeout: 10 * time.Second}
	go func() { log.Print(srv.ListenAndServe()); stop() }()
	fmt.Printf("\nOpen http://%s and create an account. Packs to try:\n"+
		"  /msg Demo|Fast xdcc batch 1-2\n  /msg Demo|Slow xdcc send #7\n  /msg Demo|Slow xdcc send #8\n"+
		"  /msg Demo|Broken xdcc send #1\n  /msg Demo|Fast xdcc send #99   (fails)\n\n", *addr)
	m.Run(ctx)
	s.Close()
	srv.Close()
}
