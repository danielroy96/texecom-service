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
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/fakepanel"
	"github.com/danielroy96/texecom-service/internal/udl"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:10001", "address to listen on")
	password := flag.String("password", "udl123", "the panel's UDL password")
	memFile := flag.String("mem", "", "config memory to load (32 KB); default: the built-in fixture")
	activity := flag.Duration("activity", 0, "if set, toggle the living room motion zone (and digi output 1, for the outputs card) this often")
	keyLockout := flag.Duration("key-lockout", time.Minute, "how long after a keypress new UDL logins go unanswered, as on the real panel")
	ignoreLogins := flag.Int("ignore-logins", 0, "leave this many UDL logins unanswered first (as when someone's typing at a keypad)")
	zone := flag.String("tz", "Europe/London", "the time zone the panel's clock runs in")
	drift := flag.Duration("clock-drift", 0, "start with the panel's clock this far ahead (negative: behind)")
	afterAlarm := flag.Bool("after-alarm", false, "start as after an alarm on zone 9: area A waits for a reset")
	loseKeyReplies := flag.Int("lose-key-replies", 0, "lose the replies to this many keypresses first, Connect and UDL each: the key is pressed but the reply never arrives")
	slowUDL := flag.Bool("slow-udl", false, "answer UDL as slowly as the live panel (about 27 ms a request, then 19200 baud 8N2)")
	slowConnect := flag.Bool("slow-connect", false, "answer Connect commands as slowly as the live panel (about 300 ms each)")
	exitDelay := flag.Duration("exit-delay", 30*time.Second, "how long arming takes (0: at once)")
	systemFlags := flag.String("system-flags", "", "system flags to start with set, by number, comma-separated (1 mains off, 8 service due: connect.SystemFlags)")
	enter := flag.Duration("enter", 0, "if set, open the front door (zone 9) this long after the area arms: its entry delay runs, then it alarms")
	flag.Parse()

	p := fakepanel.New(*password)
	p.KeyLockout = *keyLockout
	p.IgnoreLogins = *ignoreLogins
	p.ClockOffset = *drift
	p.ExitDelay = *exitDelay
	p.SlowUDL, p.SlowConnect = *slowUDL, *slowConnect
	p.LoseReplies = map[byte]int{connect.CmdKeyPress: *loseKeyReplies, udl.Key: *loseKeyReplies}
	if loc, err := time.LoadLocation(*zone); err == nil {
		p.Zone = loc
	} else {
		slog.Error("bad -tz", "err", err)
		os.Exit(1)
	}
	if *memFile != "" {
		data, err := os.ReadFile(*memFile)
		if err != nil || len(data) < udl.ConfigSize {
			slog.Error("can't load memory: need a file of at least 32 KB", "file", *memFile, "err", err)
			os.Exit(1)
		}
		copy(p.Mem, data[:udl.ConfigSize])
	}
	for _, f := range strings.Split(*systemFlags, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || n >= len(connect.SystemFlags) {
			slog.Error("bad -system-flags: want numbers 0-63", "flag", f)
			os.Exit(1)
		}
		p.SystemFlags = append(p.SystemFlags, n)
	}
	if *afterAlarm {
		p.ResetRequired = true
		p.AlarmLog(1, 1, 3, 9, 1, p.Clock().Add(-10*time.Minute)) // Entry/Exit 1 alarm, zone 9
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
				out := byte(0)
				p.Lock(func(p *fakepanel.Panel) {
					if active {
						p.Open[10] = true
						out = 1
					} else {
						delete(p.Open, 10)
					}
				})
				p.Push([]byte{connect.MsgZone, 10, p.ZoneByte(10)})
				p.SetOutput(1, out)
			}
		}()
	}
	if *enter > 0 {
		go func() {
			armed := false
			for range time.Tick(time.Second) {
				was := armed
				p.Lock(func(p *fakepanel.Panel) {
					armed = p.Armed
					if !armed && was {
						delete(p.Open, 9)
					}
				})
				if armed && !was {
					time.AfterFunc(*enter, func() { p.Enter(9) })
				}
			}
		}()
	}
	p.Serve(ln)
}
