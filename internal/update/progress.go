package update

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
)

// ProgressVersion of the file.
const ProgressVersion = 1

// RunDir holds the progress: only root writes there, everybody may read it.
const RunDir = "/run/gatecontrol-agent-update"

// ProgressFile in RunDir.
func ProgressFile() string { return filepath.Join(RunDir, "progress.json") }

// States.
const (
	Running = "run"
	Done    = "done"
	Nothing = "none" // nothing newer
	Failed  = "fail"
)

// Steps.
const (
	StepLook    = "look"
	StepLoad    = "load"
	StepInstall = "install"
	StepStart   = "start"
	StepBack    = "back"
)

// Progress is what one update has to say.
type Progress struct {
	V     int       `json:"v"`
	Run   string    `json:"run"` // one update, one name
	At    time.Time `json:"at"`
	State string    `json:"state"`
	Step  string    `json:"step"`
	From  string    `json:"from,omitempty"`
	To    string    `json:"to,omitempty"`
	Code  string    `json:"code,omitempty"`
	// Back: the computer returned to From. Changed: To is installed (also when it failed).
	Back    bool   `json:"back,omitempty"`
	Changed bool   `json:"changed,omitempty"`
	Path    string `json:"path,omitempty"`
	FreeMB  int    `json:"freeMb,omitempty"`
	NeedMB  int    `json:"needMb,omitempty"`
}

// Ended: nothing more comes.
func (p *Progress) Ended() bool { return p != nil && p.State != Running }

// Write keeps the progress at path, for everybody to read.
func (p Progress) Write(path string) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, append(b, '\n'), 0o644)
}

// ReadProgress (none: nil, nil).
func ReadProgress(path string) (*Progress, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- a fixed path
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 16<<10))
	if err != nil {
		return nil, err
	}
	var p Progress
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	if p.V != ProgressVersion {
		return nil, nil
	}
	return &p, nil
}
