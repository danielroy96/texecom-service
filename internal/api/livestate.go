package api

import (
	"context"

	"github.com/danielroy96/texecom-service/internal/connect"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/panel"
	"github.com/danielroy96/texecom-service/internal/udl"
)

// Reads that only show the panel's state use UDL when it's already logged in (tens of
// milliseconds; Connect takes about 300 whatever it's asked), and Connect otherwise: they never
// log in, and any trouble with UDL falls back to Connect. Arming, disarming and every other
// command, with the checks before and after them, use Connect alone (panel.AreaFlagsNow).

// liveRead reads n bytes at the address pick chooses, if this panel's is known and UDL is up.
func (s *Server) liveRead(ctx context.Context, pick func(memmap.LiveState) int, n int) ([]byte, bool) {
	info, ok := s.panel.Info()
	if !ok || s.mem == nil {
		return nil, false
	}
	st, ok := memmap.LiveStateFor(info.Model, info.Firmware)
	if !ok {
		return nil, false
	}
	return s.mem.ReadIfUp(ctx, link.Normal, udl.Live, pick(st), n)
}

// liveControl is where this panel keeps its control timers and tests in live memory, by its exact
// firmware; ok is false when that isn't known (or the panel isn't, yet).
func (s *Server) liveControl() (c memmap.LiveControl, ok bool) {
	info, known := s.panel.Info()
	if !known || s.mem == nil {
		return memmap.LiveControl{}, false
	}
	return memmap.LiveControlFor(info.Model, info.Firmware)
}

// writeLive writes a byte of live memory; panelmem refuses any address that isn't confirmed for
// this panel's firmware.
func (s *Server) writeLive(ctx context.Context, addr int, b byte) error {
	info, _ := s.panel.Info()
	return s.mem.WriteLive(ctx, info.Model, info.Firmware, addr, []byte{b})
}

// areaFlagsShown reads the area flags for showing, never for deciding whether to do something.
func (s *Server) areaFlagsShown(ctx context.Context) (connect.AreaFlags, error) {
	b, ok := s.liveRead(ctx, func(st memmap.LiveState) int { return st.AreaFlags }, 2*connect.AreaFlagCount)
	if !ok {
		return s.panel.AreaFlagsNow(ctx, link.Normal)
	}
	flags := make([]byte, connect.AreaFlagCount)
	for i := range flags {
		flags[i] = b[2*i]
	}
	return connect.AreaFlags{Data: flags, Size: 1}, nil
}

// systemFlagsShown reads the panel-wide conditions.
func (s *Server) systemFlagsShown(ctx context.Context) ([]byte, error) {
	if b, ok := s.liveRead(ctx, func(st memmap.LiveState) int { return st.SystemFlags }, len(connect.SystemFlagsBody())); ok {
		return b, nil
	}
	l := s.link()
	if l == nil {
		return nil, panel.ErrNoSession
	}
	return l.Request(ctx, link.Normal, connect.CmdGetSystemFlags, nil)
}

// clockShown reads the panel's clock as Get Date and Time gives it: day, month, year, hour,
// minute, second.
func (s *Server) clockShown(ctx context.Context) ([]byte, error) {
	if b, ok := s.liveRead(ctx, func(st memmap.LiveState) int { return st.Clock }, 6); ok {
		return []byte{b[3], b[4], b[5], b[0], b[1], b[2]}, nil
	}
	return s.clockNow(ctx, link.Normal)
}

// clockNow asks for the panel's clock over Connect.
func (s *Server) clockNow(ctx context.Context, p link.Priority) ([]byte, error) {
	l := s.link()
	if l == nil {
		return nil, panel.ErrNoSession
	}
	return l.Request(ctx, p, connect.CmdGetDateTime, nil)
}
