// memwatch watches parts of the panel's memory through the gateway and prints every byte that
// changes, for mapping what the panel keeps where (device status, activation
// counts, wireless signal). Start it, wait while it learns which bytes change by themselves (the
// clock, the keypad screen), then do one thing at a time at the panel (unplug a keypad, open a
// door) and see which addresses move. Type a note and press Enter to mark the output.
//
// If the service runs on another machine, tunnel to its gateway first.
//
//	ssh -L 8710:127.0.0.1:8710 you@your-server   (if the service runs elsewhere)
//	GATEWAY_TOKEN=… go run ./cmd/memwatch -range live:0x1600-0x1700 -range config:0x5518-0x5640
//
// A gateway with gateway.home_assistant set needs a Home Assistant admin's access token for a raw
// read too (it's a POST): set HA_TOKEN to a long-lived one.
//
// Codes and passwords are watched too, but only that they changed is printed, not the bytes, unless
// -show-secrets is given.
//
// It only reads (POST /v1/raw/read). Every read
// is a UDL request on the panel's 19200-baud line, which the alarm shares: watch a few hundred
// bytes at a time, not the whole 64 KB, and keep -every at a second or more.
package main

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type span struct {
	region   string
	from, to int // [from, to)
}

func (s span) String() string { return fmt.Sprintf("%s:%#06x-%#06x", s.region, s.from, s.to) }

type spans []span

func (s *spans) String() string { return fmt.Sprint(*s) }

func (s *spans) Set(v string) error {
	region, rng, ok := strings.Cut(v, ":")
	if !ok || (region != "live" && region != "config") {
		return errors.New("want live:FROM-TO or config:FROM-TO")
	}
	a, b, ok := strings.Cut(rng, "-")
	from, err1 := strconv.ParseInt(a, 0, 32)
	to, err2 := strconv.ParseInt(b, 0, 32)
	if !ok || err1 != nil || err2 != nil || to <= from {
		return errors.New("want FROM-TO, such as 0x1600-0x1700")
	}
	*s = append(*s, span{region, int(from), int(to)})
	return nil
}

// maxRead keeps each request small enough to run at normal priority on the service.
const maxRead = 1024

type client struct {
	url, token string
	haToken    string // a Home Assistant admin's access token, for a gateway that checks sign-ins
	http       *http.Client
}

// read returns the span's bytes, and marks which addresses hold secrets.
func (c *client) read(s span, secret map[int]bool) ([]byte, error) {
	out := make([]byte, 0, s.to-s.from)
	for at := s.from; at < s.to; at += maxRead {
		n := min(maxRead, s.to-at)
		body, _ := json.Marshal(map[string]any{"region": s.region, "address": at, "length": n})
		req, _ := http.NewRequest("POST", c.url+"/v1/raw/read", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+c.token)
		if c.haToken != "" {
			req.Header.Set("X-Home-Assistant-Token", c.haToken)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		var reply struct {
			Data   string   `json:"data"`
			Secret [][2]int `json:"secret"`
			Error  string   `json:"error"`
		}
		err = json.NewDecoder(resp.Body).Decode(&reply)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("%s: %d %s", s, resp.StatusCode, reply.Error)
		}
		data, err := hex.DecodeString(reply.Data)
		if err != nil {
			return nil, err
		}
		out = append(out, data...)
		for _, r := range reply.Secret {
			for a := r[0]; a < r[1]; a++ {
				secret[a] = true
			}
		}
	}
	return out, nil
}

func stamp() string { return time.Now().Format("15:04:05.0") }

func printable(b []byte) string {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 0x20 && c < 0x7F {
			out[i] = c
		} else {
			out[i] = '.'
		}
	}
	return string(out)
}

func main() {
	var watch spans
	flag.Var(&watch, "range", "region:FROM-TO to watch, such as live:0x1600-0x1700 (repeatable)")
	url := flag.String("url", "http://127.0.0.1:8710", "the gateway")
	every := flag.Duration("every", 2*time.Second, "how often to read")
	learn := flag.Duration("learn", 65*time.Second, "at first, how long to watch for bytes that change by themselves (ignored afterwards; 0 to show everything)")
	show := flag.Bool("show-secrets", false, "print codes and passwords that change, not just where")
	flag.Parse()
	token := os.Getenv("GATEWAY_TOKEN")
	if len(watch) == 0 || token == "" {
		fmt.Fprintln(os.Stderr, "usage: GATEWAY_TOKEN=… [HA_TOKEN=…] memwatch -range live:0x1600-0x1700 [-range …]")
		flag.PrintDefaults()
		os.Exit(2)
	}
	c := &client{strings.TrimRight(*url, "/"), token, os.Getenv("HA_TOKEN"), &http.Client{Timeout: 30 * time.Second}}

	notes := make(chan string)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			notes <- sc.Text()
		}
	}()

	prev := make([][]byte, len(watch))
	noisy, secret := make([]map[int]bool, len(watch)), make([]map[int]bool, len(watch))
	for i := range noisy {
		noisy[i], secret[i] = map[int]bool{}, map[int]bool{}
	}
	started := time.Now()
	learning := *learn > 0
	if learning {
		fmt.Printf("%s learning for %s which bytes change by themselves: don't touch the panel yet\n", stamp(), *learn)
	}
	tick := time.NewTicker(*every)
	defer tick.Stop()
	for {
		if learning && time.Since(started) >= *learn {
			learning = false
			n := 0
			for _, m := range noisy {
				n += len(m)
			}
			fmt.Printf("%s ready: ignoring %d bytes that changed by themselves. Type a note and Enter to mark what you do.\n", stamp(), n)
		}
		for i, s := range watch {
			data, err := c.read(s, secret[i])
			if err != nil {
				fmt.Printf("%s read failed: %v\n", stamp(), err)
				continue
			}
			if prev[i] != nil {
				hidden := secret[i]
				if *show {
					hidden = nil
				}
				report(s, prev[i], data, noisy[i], hidden, learning)
			}
			prev[i] = data
		}
		select {
		case note := <-notes:
			fmt.Printf("%s ---- %s ----\n", stamp(), note)
		case <-tick.C:
		}
	}
}

// report prints each run of changed bytes (or, while learning, notes them as noise). Of the
// addresses in secret, only that they changed.
func report(s span, old, now []byte, noisy, secret map[int]bool, learning bool) {
	for i := 0; i < len(now) && i < len(old); i++ {
		if old[i] == now[i] || noisy[s.from+i] {
			continue
		}
		if learning {
			noisy[s.from+i] = true
			continue
		}
		j := i
		for j < len(now) && old[j] != now[j] && !noisy[s.from+j] && secret[s.from+j] == secret[s.from+i] {
			j++
		}
		if secret[s.from+i] {
			fmt.Printf("%s %s %#06x  %d bytes of a code or password changed\n", stamp(), s.region, s.from+i, j-i)
			i = j - 1
			continue
		}
		fmt.Printf("%s %s %#06x  % x -> % x  %q\n", stamp(), s.region, s.from+i, old[i:j], now[i:j], printable(now[i:j]))
		i = j - 1 // the byte at j may start another run
	}
}
