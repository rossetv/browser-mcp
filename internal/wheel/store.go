package wheel

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"browser-mcp/internal/wire"
)

// saved is what outlives a restart.
type saved struct {
	Holder wire.Holder `json:"holder"`
	// Asked is the site a hand-back adds besides the one on screen.
	Asked string   `json:"asked,omitempty"`
	Sites []string `json:"sites"`
}

// syncFile is a variable so that tests need not wait on the disk.
var syncFile = (*os.File).Sync

// load never fails open: whatever cannot be read and understood is a lock.
func load(path string) saved {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return saved{Holder: wire.HolderClaude}
	}
	var s saved
	if err != nil || json.Unmarshal(b, &s) != nil {
		return saved{Holder: wire.HolderLocked}
	}
	switch s.Holder {
	case wire.HolderClaude, wire.HolderPerson, wire.HolderLocked:
		return s
	}
	return saved{Holder: wire.HolderLocked}
}

// store replaces the file in one step, so that a crash leaves the old or the new.
func store(path string, s saved) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(b)
	if err = errors.Join(err, syncFile(f), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(syncFile(d), d.Close())
}
