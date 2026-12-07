package export

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

// LedgerHeader is the header row of Root/exports/<target>.tsv.
var LedgerHeader = []string{"key", "hash", "remote_id"}

// scopeKey is a reserved ledger row: its hash column holds the remote scope
// (user, graph, agent, dataset or vault) that the other rows belong to.
const scopeKey = "@scope"

type ledgerRow struct {
	Hash     string
	RemoteID string
}

// ledger records what an export sent: item key, hash of the exported
// content, and the id the remote side gave the item.
type ledger struct {
	path  string
	rows  map[string]ledgerRow
	dirty bool
}

func ledgerPath(root, target string) string {
	return filepath.Join(root, "exports", target+".tsv")
}

func openLedger(root, target string) (*ledger, error) {
	l := &ledger{path: ledgerPath(root, target), rows: map[string]ledgerRow{}}
	data, err := os.ReadFile(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("export: read ledger: %w", err)
	}
	rows, err := format.ReadTSV(data, LedgerHeader)
	if err != nil {
		return nil, fmt.Errorf("export: ledger %s: %w", l.path, err)
	}
	for _, r := range rows {
		if r[0] == "" {
			continue
		}
		l.rows[r[0]] = ledgerRow{Hash: r[1], RemoteID: r[2]}
	}
	return l, nil
}

func (l *ledger) get(key string) (ledgerRow, bool) {
	r, ok := l.rows[key]
	return r, ok
}

func (l *ledger) put(key, hash, remote string) {
	if old, ok := l.rows[key]; ok && old.Hash == hash && old.RemoteID == remote {
		return
	}
	l.rows[key] = ledgerRow{Hash: hash, RemoteID: remote}
	l.dirty = true
}

func (l *ledger) drop(key string) {
	if _, ok := l.rows[key]; ok {
		delete(l.rows, key)
		l.dirty = true
	}
}

// keys returns the ledger keys in sorted order.
func (l *ledger) keys() []string {
	out := make([]string, 0, len(l.rows))
	for k := range l.rows {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkScope refuses to mix remote scopes in one ledger: rows written for
// one user, graph, agent, dataset or vault must not be updated or deleted in
// another.
func (l *ledger) checkScope(target, scope string) error {
	if old, ok := l.rows[scopeKey]; ok && old.Hash != scope {
		return fmt.Errorf("export: %s ledger %s was written for %q, this export targets %q; move the ledger away to export to the new scope", target, l.path, old.Hash, scope)
	}
	l.put(scopeKey, scope, "")
	return nil
}

// save writes the ledger atomically (temp file + rename, mode 0600, folder
// 0700). It writes nothing when no row changed.
func (l *ledger) save() error {
	if !l.dirty {
		return nil
	}
	rows := make([][]string, 0, len(l.rows))
	for _, k := range l.keys() {
		r := l.rows[k]
		rows = append(rows, []string{k, r.Hash, r.RemoteID})
	}
	if err := writeFileAtomic(l.path, format.WriteTSV(LedgerHeader, rows)); err != nil {
		return fmt.Errorf("export: write ledger: %w", err)
	}
	l.dirty = false
	return nil
}

// writeFileAtomic writes data to path through a temp file in the same
// folder, then renames it. New folders get mode 0700, the file 0600.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// run is the shared state of one export: ledger, report and dry-run flag.
type run struct {
	target string
	opt    Options
	led    *ledger
	rep    *Report
}

func startRun(target string, in *Input, opt Options, scope string) (*run, error) {
	if in == nil {
		return nil, fmt.Errorf("export: %s: nil input", target)
	}
	if strings.TrimSpace(in.Root) == "" {
		return nil, fmt.Errorf("export: %s: Input.Root is empty (the ledger lives in Root/exports)", target)
	}
	led, err := openLedger(in.Root, target)
	if err != nil {
		return nil, err
	}
	if err := led.checkScope(target, scope); err != nil {
		return nil, err
	}
	return &run{target: target, opt: opt, led: led, rep: &Report{Target: target}}, nil
}

// finish saves the ledger (also after a partial failure, so the next run
// resumes without duplicates) unless this is a dry run.
func (r *run) finish(err error) (*Report, error) {
	if !r.opt.DryRun {
		if serr := r.led.save(); serr != nil {
			err = errors.Join(err, serr)
		}
	}
	return r.rep, err
}

func (r *run) record(key, action, remote string) {
	r.rep.Items = append(r.rep.Items, ItemResult{Key: key, Action: action, RemoteID: remote})
	switch action {
	case ActionCreate:
		r.rep.Created++
	case ActionUpdate:
		r.rep.Updated++
	case ActionSkip, ActionConflict:
		r.rep.Skipped++
	case ActionDelete:
		r.rep.Deleted++
	}
}

// created records a new remote item.
func (r *run) created(key, hash, remote string) {
	r.led.put(key, hash, remote)
	r.record(key, ActionCreate, remote)
}

// updated records a changed remote item.
func (r *run) updated(key, hash, remote string) {
	r.led.put(key, hash, remote)
	r.record(key, ActionUpdate, remote)
}

// skipped records an unchanged item.
func (r *run) skipped(key, remote string) { r.record(key, ActionSkip, remote) }

// deleted records a removed remote item and drops it from the ledger.
func (r *run) deleted(key, remote string) {
	r.led.drop(key)
	r.record(key, ActionDelete, remote)
}

// want is one item the input asks to export.
type want struct {
	key  string
	hash string
}

// step is the planned action for one wanted item.
type step struct {
	idx    int // index into the wanted items
	action string
	old    ledgerRow // ledger row, for updates and skips
}

// plan compares the wanted items with the ledger. managed selects the
// ledger keys this target may delete; reserved keys (starting with '@') are
// never deleted. Deletes come back in key order.
func (r *run) plan(items []want, managed func(key string) bool) ([]step, []string, error) {
	seen := make(map[string]bool, len(items))
	steps := make([]step, 0, len(items))
	for i, it := range items {
		if seen[it.key] {
			return nil, nil, fmt.Errorf("export: %s: duplicate item key %q", r.target, it.key)
		}
		seen[it.key] = true
		old, ok := r.led.get(it.key)
		switch {
		case !ok:
			steps = append(steps, step{idx: i, action: ActionCreate})
		case old.Hash == it.hash:
			steps = append(steps, step{idx: i, action: ActionSkip, old: old})
		default:
			steps = append(steps, step{idx: i, action: ActionUpdate, old: old})
		}
	}
	var deletes []string
	for _, k := range r.led.keys() {
		if seen[k] || strings.HasPrefix(k, "@") || (managed != nil && !managed(k)) {
			continue
		}
		deletes = append(deletes, k)
	}
	return steps, deletes, nil
}
