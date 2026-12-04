// fake-panel serves a simulated Premier Elite 64 on a TCP port, for developing against the
// service (and texecom-dashboard through it) without touching the real alarm.
//
//	go run ./cmd/fake-panel -listen 127.0.0.1:10001 -password udl123 -activity 10s
//
// Point the service's bridge at it (config.yml: bridge.host/port) with UDL_PASSWORD to match.
package main

import (
	"flag"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/udl"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:10001", "address to listen on")
	password := flag.String("password", "udl123", "the panel's UDL password")
	memFile := flag.String("mem", "", "config memory to load (32 KB); default: the built-in fixture")
	activity := flag.Duration("activity", 0, "if set, toggle the living room motion zone this often")
	keyLockout := flag.Duration("key-lockout", time.Minute, "how long after a keypress new UDL logins go unanswered, as on the real panel")
	ignoreLogins := flag.Int("ignore-logins", 0, "leave this many UDL logins unanswered first (as when someone's typing at a keypad)")
	flag.Parse()

	p := fakepanel.New(*password)
	p.KeyLockout = *keyLockout
	p.IgnoreLogins = *ignoreLogins
	if *memFile != "" {
		data, err := os.ReadFile(*memFile)
		if err != nil || len(data) < udl.ConfigSize {
			slog.Error("can't load memory: need a file of at least 32 KB", "file", *memFile, "err", err)
			os.Exit(1)
		}
		copy(p.Mem, data[:udl.ConfigSize])
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		slog.Error("listen", "err", err)
		os.Exit(1)
	}
	slog.Info("fake panel listening", "addr", ln.Addr().String(), "panel", fakepanel.Ident)
	if *activity > 0 {
		go func() {
			active := false
			for range time.Tick(*activity) {
				active = !active
				state := byte(0)
				p.Lock(func(p *fakepanel.Panel) {
					if active {
						state = 1
						p.Open[10] = true
					} else {
						delete(p.Open, 10)
					}
				})
				p.Push([]byte{connect.MsgZone, 10, state})
			}
		}()
	}
	p.Serve(ln)
}
