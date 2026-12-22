package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielroy96/texecom-service/internal/history"
	"github.com/danielroy96/texecom-service/internal/link"
	"github.com/danielroy96/texecom-service/internal/memmap"
	"github.com/danielroy96/texecom-service/internal/wintex"
)

// Backups are config snapshots and Wintex files: compare one with the panel, put its settings
// back (the fields PATCH may write, and codes, tags and the UDL password, one item at a time), or
// export a snapshot for Wintex.
//
//	POST /v1/backups/compare?name=FILE   the file as the body: a Wintex .def or .tdf, or an
//	                                     account zip (.cif and .tdf, as the export makes)
//	POST /v1/backups/compare?snapshot=N  a snapshot instead
//	POST /v1/backups/restore             {"plan": [...], "confirm_risk": bool}: the compare's plan,
//	                                     or the items of it to put back
//	GET  /v1/snapshots/{id}/wintex       the snapshot as a Wintex account (zip)

// maxBackupFile is the largest file compare takes: a 256 KB Elite 640 image, its records and a .cif.
const maxBackupFile = 1 << 20

// backupFile is what compare found in the file it was given.
type backupFile struct {
	Kind     string `json:"kind"`               // "def", "tdf", "account" or "snapshot"
	Name     string `json:"name,omitempty"`     // the file name, if given
	Model    string `json:"model,omitempty"`    // as the file says, when it does
	Version  string `json:"version,omitempty"`  // firmware major or major.minor, when the file says
	Records  int    `json:"records,omitempty"`  // Wintex's own labels: kept by Wintex, not the panel
	Snapshot int    `json:"snapshot,omitempty"` // for kind "snapshot"
	Secrets  bool   `json:"secrets"`            // it holds the codes, tags and UDL password
	image    []byte
}

// planItem is one item's settings to put back: PATCH's values and expect.
type planItem struct {
	Resource string            `json:"resource"`
	Number   int               `json:"number"`
	Item     string            `json:"item,omitempty"`
	Values   map[string]any    `json:"values"`
	Expect   map[string]any    `json:"expect"`
	Risks    map[string]string `json:"risks,omitempty"`
}

// heldChange is a difference restore won't put back, and why.
type heldChange struct {
	history.FieldChange
	Reason string `json:"reason"`
}

func (s *Server) compareBackup(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	m, err := s.memmap()
	if err != nil {
		return err
	}
	info, _ := s.panel.Info()
	var f backupFile
	if q := r.URL.Query().Get("snapshot"); q != "" {
		id, err := strconv.Atoi(q)
		if err != nil {
			return httpError{http.StatusNotFound, "no such snapshot", nil}
		}
		sn, data, err := h.Snapshots.Get(id)
		if errors.Is(err, history.ErrNoSnapshot) {
			return httpError{http.StatusNotFound, "no such snapshot", nil}
		} else if err != nil {
			return err
		}
		f = backupFile{Kind: "snapshot", Snapshot: id, Model: sn.Panel, Version: sn.Firmware, image: data}
	} else {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBackupFile))
		if err != nil {
			return httpError{http.StatusRequestEntityTooLarge, "that file is too big for a panel backup", nil}
		}
		if f, err = readBackupFile(body, r.URL.Query().Get("name")); err != nil {
			return httpError{http.StatusUnprocessableEntity, err.Error(), nil}
		}
	}
	if err := fitsPanel(f, m, info.Model, info.Firmware); err != nil {
		return httpError{http.StatusUnprocessableEntity, err.Error(), map[string]any{"file": f}}
	}
	list := h.Snapshots.List()
	if len(list) == 0 {
		return httpError{http.StatusConflict, "no snapshot of the panel yet: take one first", nil}
	}
	latest, panelNow, err := h.Snapshots.Get(list[0].ID)
	if err != nil {
		return err
	}
	if latest.Panel != info.Model {
		return httpError{http.StatusConflict, "the latest snapshot is of another panel: take one first", nil}
	}
	// The panel compared with is the latest snapshot with the app's own writes since laid over it
	// (from the journal). A change at a keypad is snapshotted shortly after: until then, wait.
	if _, due := h.SnapshotDue(); due {
		return httpError{http.StatusConflict, "the panel's settings changed at a keypad since the latest snapshot, and a new one is due shortly: compare again in a minute",
			map[string]any{"code": CodeSnapshotDue}}
	}
	applyJournal(panelNow, h.Writes.List(), latest.Taken)
	ignore := h.Ignored(m)
	if f.Kind == "def" {
		// Wintex's factory defaults come with the factory's codes, which must never replace the panel's.
		ignore = slices.Concat(ignore, m.SecretRanges())
	} else {
		f.Secrets = m.HasSecrets(f.image)
	}
	diff := history.Compare(m, ignore, panelNow, f.image)
	plan, held := s.planRestore(m, diff.Changes)
	if plan, held, err = s.refreshPlan(r.Context(), m, plan, held); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": f, "panel": latest, "changes": diff.Changes,
		"unmapped": len(diff.Unmapped), "plan": plan, "held": held})
	return nil
}

// heldSecret is why a restore won't write value to a secret field, or "".
func (s *Server) heldSecret(res memmap.Resource, number int, f memmap.Field, value any) string {
	v, _ := value.(string)
	switch {
	case !f.Restorable():
		return "not verified on this panel (" + string(f.Status) + ")"
	case !s.gw.Codes:
		return "codes off"
	case res.Key == "users" && f.Key == "code" && number <= 1 && v == "":
		return "no code" // the engineer and master must always have one
	case f.PanelLogin && len(v) < 4:
		return "unreadable" // the panel takes no login with fewer (Connect's is 4 to 16)
	}
	if _, err := f.Encode(make([]byte, f.Size), value); err != nil {
		return "unreadable"
	}
	return ""
}

// planRestore turns the differences from the panel into PATCHes of the fields that may be put
// back; the rest are held, with the reason. The item with the password the service logs in with
// comes last.
func (s *Server) planRestore(m *memmap.Map, changes []history.FieldChange) ([]planItem, []heldChange) {
	plan, held := []planItem{}, []heldChange{}
	at := map[string]int{}
	for _, c := range changes {
		res, _ := m.Resource(c.Resource)
		f, _ := res.Field(c.Field)
		i, _ := res.Index(c.Number)
		reason := ""
		switch {
		case !f.Stored():
			continue // worked out from other fields, which are in the list themselves
		case f.ReadOnly:
			reason = "read-only"
		case s.overlapsProtected(f.Addr(i), f.Size):
			reason = "protected"
		case f.Kind == memmap.Secret && s.heldSecret(res, c.Number, f, c.New) != "":
			reason = s.heldSecret(res, c.Number, f, c.New)
		case !s.restorable(f):
			reason = "not verified on this panel (" + string(f.Status) + ")"
		}
		if reason != "" {
			held = append(held, heldChange{c, reason})
			continue
		}
		key := fmt.Sprint(c.Resource, "/", c.Number)
		n, ok := at[key]
		if !ok {
			n = len(plan)
			at[key] = n
			plan = append(plan, planItem{Resource: c.Resource, Number: c.Number, Item: c.Item, Values: map[string]any{}, Expect: map[string]any{}})
		}
		plan[n].Values[c.Field], plan[n].Expect[c.Field] = c.New, c.Old
		if f.Risk != "" {
			if plan[n].Risks == nil {
				plan[n].Risks = map[string]string{}
			}
			plan[n].Risks[c.Field] = f.Risk
		}
	}
	login := func(p planItem) int {
		res, _ := m.Resource(p.Resource)
		for key := range p.Values {
			if f, _ := res.Field(key); f.PanelLogin {
				return 1
			}
		}
		return 0
	}
	slices.SortStableFunc(plan, func(a, b planItem) int { return login(a) - login(b) })
	return plan, held
}

// applyJournal lays the app's writes made after `since` over a snapshot image, in journal order.
func applyJournal(image []byte, writes []history.Write, since time.Time) {
	// Writes.List returns newest first. Replay oldest first so the latest write
	// wins even when a restore and its undo have the same timestamp.
	for _, e := range slices.Backward(writes) {
		t, err := time.Parse(time.RFC3339, e.Time)
		if err != nil || t.Before(since.Truncate(time.Second)) || e.Result == history.Failed || e.New == "" {
			continue
		}
		data, err := hex.DecodeString(e.New)
		if err != nil || e.Address < 0 || e.Address+len(data) > len(image) {
			continue
		}
		copy(image[e.Address:], data)
	}
}

// refreshPlan sets each plan item's expect from the panel as it is now (cached reads, which writes
// and the panel's change events keep current), and drops fields already as the file has them.
func (s *Server) refreshPlan(ctx context.Context, m *memmap.Map, plan []planItem, held []heldChange) ([]planItem, []heldChange, error) {
	out := plan[:0]
	for _, p := range plan {
		res, _ := m.Resource(p.Resource)
		i, _ := res.Index(p.Number)
		item, err := s.readItem(ctx, res, i, CacheAge, link.Normal)
		if err != nil {
			return nil, nil, err
		}
		now := item["values"].(map[string]any)
		after := maps.Clone(now)
		maps.Copy(after, p.Values)
		for key, want := range p.Values {
			f, _ := res.Field(key)
			same, reason := memmap.Equal(now[key], want), ""
			if pw, _ := now[key].(string); !f.Applies(after) {
				reason = "inapplicable"
			} else if f.PanelLogin && !s.mem.LogsInWith(pw) {
				reason = "not the login" // applyItem would refuse it
			}
			if !same && reason != "" {
				held = append(held, heldChange{history.FieldChange{Resource: p.Resource, Number: p.Number, Item: p.Item, Field: key, Old: now[key], New: want}, reason})
			}
			if same || reason != "" {
				delete(p.Values, key)
				delete(p.Expect, key)
				delete(p.Risks, key)
				continue
			}
			p.Expect[key] = now[key]
		}
		if len(p.Values) > 0 {
			out = append(out, p)
		}
	}
	return out, held, nil
}

func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Plan        []planItem `json:"plan"`
		By          string     `json:"by"`
		ConfirmRisk bool       `json:"confirm_risk"`
		// Group continues an earlier request's restore (an app sending a long plan in parts), so
		// the whole restore undoes as one. Only a restore group is taken.
		Group string `json:"group"`
		// CodesToCome are the user codes in the parts still to be sent, by user number: two users
		// swapping codes across parts isn't a clash.
		CodesToCome map[int]string `json:"codes_to_come"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return httpError{http.StatusBadRequest, "body must be a JSON object with the plan", nil}
	}
	if len(body.Plan) == 0 {
		return httpError{http.StatusBadRequest, "nothing to put back: the plan is empty", nil}
	}
	m, err := s.memmap()
	if err != nil {
		return err
	}
	// Check all of it before writing any of it: a restore stopped halfway by a field it couldn't
	// write would leave the panel neither one thing nor the other.
	type step struct {
		res memmap.Resource
		i   int
	}
	steps := make([]step, len(body.Plan))
	risks := map[string]map[string]string{}
	var users memmap.Resource
	codes, codesToCome := map[int]string{}, map[int]string{}
	for n, p := range body.Plan {
		res, ok := m.Resource(p.Resource)
		if !ok {
			return httpError{http.StatusBadRequest, fmt.Sprintf("no such setting %q", p.Resource), nil}
		}
		i, ok := res.Index(p.Number)
		if !ok {
			return httpError{http.StatusBadRequest, fmt.Sprintf("no %s %d", p.Resource, p.Number), nil}
		}
		for key, value := range p.Values {
			f, ok := res.Field(key)
			if !ok || !s.restorable(f) || s.overlapsProtected(f.Addr(i), f.Size) ||
				f.Kind == memmap.Secret && s.heldSecret(res, p.Number, f, value) != "" {
				return httpError{http.StatusForbidden, fmt.Sprintf("%s %d: %s can't be changed", p.Resource, p.Number, key), nil}
			}
			if res.Key == "users" && key == "code" {
				users = res
				codes[i], _ = value.(string)
			}
			if f.Risk != "" {
				item := fmt.Sprint(p.Resource, "/", p.Number)
				if risks[item] == nil {
					risks[item] = map[string]string{}
				}
				risks[item][key] = f.Risk
			}
		}
		steps[n] = step{res, i}
	}
	for number, code := range body.CodesToCome {
		if i, ok := users.Index(number); ok {
			codesToCome[i] = code
		}
	}
	if len(risks) > 0 && !body.ConfirmRisk {
		return httpError{http.StatusPreconditionRequired, "a risky setting would change: confirm it (confirm_risk)",
			map[string]any{"code": CodeConfirmRisk, "risks": risks}}
	}
	release, err := s.actions.try(r.Context(), "restoring a backup", ActionWait)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	group := fmt.Sprintf("restore-%d", time.Now().UnixMilli()) // its writes undo together
	if restoreGroup.MatchString(body.Group) {
		group = body.Group
	}
	done := []map[string]any{}
	if err := s.codesFree(ctx, users, codes, codesToCome); err != nil {
		return err
	}
	for n, p := range body.Plan {
		// Before every item: a restore takes a while, and someone may set the alarm meanwhile.
		err := s.checkWritable(ctx)
		if err == nil {
			var item map[string]any
			item, err = s.applyItem(ctx, steps[n].res, steps[n].i, itemChange{Values: p.Values, Expect: p.Expect, By: who(r, body.By), byID: whoID(r), ConfirmRisk: true, group: group, restore: true})
			if err == nil {
				done = append(done, map[string]any{"resource": p.Resource, "number": p.Number, "changed": item["changed"]})
				continue
			}
		}
		stopped := stoppedAt(err, n, done)
		// A single item may need several writes. Even the first item
		// can leave settings to undo if a later field was refused.
		if len(done) > 0 || stopped.extra["written"] != nil {
			stopped.extra["group"] = group
			if s.History != nil {
				s.History.SnapshotSoon("restore stopped partway")
			}
		}
		return stopped
	}
	if s.History != nil {
		s.History.SnapshotSoon("restored")
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "done": done, "group": group})
	return nil
}

// stoppedAt is a restore's error at step n, with what it had done by then.
func stoppedAt(err error, n int, done []map[string]any) httpError {
	he, ok := err.(httpError)
	if !ok {
		he = httpError{http.StatusBadGateway, err.Error(), nil}
	}
	extra := map[string]any{"stopped_at": n, "done": done}
	for k, v := range he.extra {
		extra[k] = v
	}
	return httpError{he.status, fmt.Sprintf("stopped at step %d of the plan: %s", n+1, he.msg), extra}
}

// readBackupFile reads a Wintex .def or .tdf, or a zip holding an account's .tdf (and its .cif).
func readBackupFile(b []byte, name string) (backupFile, error) {
	f := backupFile{Kind: "tdf", Name: name}
	if model, major, ok := defName(name); ok {
		f.Kind, f.Model, f.Version = "def", model, major
	}
	if bytes.HasPrefix(b, []byte("PK\x03\x04")) {
		return readAccountZip(b, name)
	}
	t, err := wintex.ReadTDF(b)
	if err != nil {
		return f, err
	}
	f.image, f.Records = t.Image, len(t.Records)
	return f, nil
}

func readAccountZip(b []byte, name string) (backupFile, error) {
	f := backupFile{Kind: "account", Name: name}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return f, fmt.Errorf("not a zip Wintex can use: %w", err)
	}
	var tdf, cif []byte
	for _, zf := range zr.File {
		ext := strings.ToLower(zf.Name[max(0, len(zf.Name)-4):])
		if ext != ".tdf" && ext != ".cif" {
			continue
		}
		if (ext == ".tdf" && tdf != nil) || (ext == ".cif" && cif != nil) {
			return f, errors.New("the zip holds more than one account: give it one")
		}
		rc, err := zf.Open()
		if err != nil {
			return f, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxBackupFile+1))
		rc.Close()
		if err != nil {
			return f, err
		}
		if len(data) > maxBackupFile {
			return f, errors.New("a file in the zip is too big for a panel backup")
		}
		if ext == ".tdf" {
			tdf = data
		} else {
			cif = data
		}
	}
	if tdf == nil {
		return f, errors.New("no .tdf in the zip: that's the file with the panel's settings")
	}
	t, err := wintex.ReadTDF(tdf)
	if err != nil {
		return f, err
	}
	f.image, f.Records = t.Image, len(t.Records)
	if cif != nil {
		c, err := wintex.ReadCIF(cif)
		if err != nil {
			return f, err
		}
		f.Model, _ = wintex.ModelOf(c.PanelType)
		f.Version = c.Version
	}
	return f, nil
}

// defName reads the model and firmware major from a Wintex defaults file's name, PE64_V6_ENG.def.
var defNameRE = regexp.MustCompile(`(?i)^PE(\d+)_V(\d+)_\w+\.def$`)

func defName(name string) (model, major string, ok bool) {
	sm := defNameRE.FindStringSubmatch(name)
	if sm == nil {
		return "", "", false
	}
	return "Elite " + sm[1], sm[2], true
}

var versionRE = regexp.MustCompile(`(\d+)(?:\.(\d+))?`)

// fitsPanel refuses a file for another model or firmware major: the memory maps differ.
func fitsPanel(f backupFile, m *memmap.Map, model, firmware string) error {
	if len(f.image) != m.ConfigBytes() {
		return fmt.Errorf("the file holds %d bytes of settings and this panel has %d: it's for another model", len(f.image), m.ConfigBytes())
	}
	if f.Model != "" && f.Model != model {
		return fmt.Errorf("the file is for an %s and this panel is an %s", f.Model, model)
	}
	if f.Version != "" {
		fv, pv := versionRE.FindStringSubmatch(f.Version), versionRE.FindStringSubmatch(firmware)
		if fv == nil || pv == nil || fv[1] != pv[1] {
			return fmt.Errorf("the file is for firmware %s and this panel runs %s: the settings are laid out differently", f.Version, firmware)
		}
	}
	return nil
}

// exportWintex writes a snapshot as a Wintex account: Snapshot<id>.cif and .tdf in a zip, with
// a note. The whole image goes in, codes and passwords too (unless the snapshot was taken before
// they were kept).
func (s *Server) exportWintex(w http.ResponseWriter, r *http.Request) error {
	h, err := s.history()
	if err != nil {
		return err
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		return httpError{http.StatusNotFound, "no such snapshot", nil}
	}
	sn, data, err := h.Snapshots.Get(id)
	if errors.Is(err, history.ErrNoSnapshot) {
		return httpError{http.StatusNotFound, "no such snapshot", nil}
	} else if err != nil {
		return err
	}
	b, err := wintexAccount(sn, data)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="Snapshot%d.zip"`, id))
	w.Write(b)
	return nil
}

// The notes that go in the export: what's in the file, and what sending it would do.
const (
	wintexNote = `This is a Wintex account made from a texecom-service snapshot of the panel's settings.

KEEP IT PRIVATE. It holds every user code, proximity tag, keyfob and password on the panel, the
UDL password included, and nothing in it is encrypted. Delete it when you've finished with it.

It's a whole backup: sending all of it to the panel from Wintex puts the panel back as it was,
codes and UDL password included. If the UDL password was different then, change
texecom-service's to match, or it can't log in.
` + wintexOpen
	// For a snapshot taken without them (Snapshot.Secrets false).
	wintexNoteNoSecrets = `This is a Wintex account made from a texecom-service snapshot of the panel's settings.

NEVER SEND THE WHOLE ACCOUNT TO THE PANEL. This snapshot was taken without some or all of the
user codes, proximity tags and UDL password, so the file holds blanks there: sending it would
clear them, the engineer's and master's codes too. Look at it in Wintex, or send single pages,
never User Codes or UDL options. For a whole backup, take a new snapshot and export that.
` + wintexOpen
	wintexOpen = `
To open it in Wintex: Accounts, Restore Account Data, and choose the folder you unzipped it to.
`
)

// panelLogin is the UDL password in a snapshot, or "".
func panelLogin(sn history.Snapshot, data []byte) string {
	m := memmap.For(sn.Panel, sn.Firmware)
	if m == nil {
		return ""
	}
	for _, res := range m.Resources {
		for _, f := range res.Fields {
			if a := f.Base; f.PanelLogin && a+f.Size <= len(data) {
				b := data[a : a+f.Size]
				if pw, _ := f.Decode(b).(string); f.Secret.Holds(b) {
					return pw
				}
			}
		}
	}
	return ""
}

func wintexAccount(sn history.Snapshot, data []byte) ([]byte, error) {
	ref := fmt.Sprintf("Snapshot%d", sn.ID)
	pt, _ := wintex.PanelType(sn.Panel)
	version := ""
	if v := versionRE.FindStringSubmatch(sn.Firmware); v != nil {
		version = v[0]
	}
	cif := &wintex.CIF{Ref: ref, Name: fmt.Sprintf("Snapshot %d, %s", sn.ID, sn.Taken.Format("2 Jan 2006 15:04")),
		PanelType: pt, Version: version}
	note := wintexNoteNoSecrets
	if m := memmap.For(sn.Panel, sn.Firmware); m != nil && m.HasSecrets(data) {
		note = wintexNote
	}
	cif.UDLPassword = panelLogin(sn, data)
	tdf := &wintex.TDF{Image: data}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct {
		name string
		data []byte
	}{{ref + ".cif", cif.Bytes()}, {ref + ".tdf", tdf.Bytes()}, {"README.txt", []byte(note)}} {
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: sn.Taken})
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var restoreGroup = regexp.MustCompile(`^restore-\d{1,19}$`)
