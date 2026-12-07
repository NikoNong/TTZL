// Package savemanager implements the audited mobile save interchange protocol.
// Callers must hold their game lifecycle lock throughout Apply, Restore and Recover.
// IsRunning is a second guard, not a substitute for serializing game starts.
package savemanager

import (
	"errors"
	"sync"
)

type Target string
type Operation string

// An empty operation preserves the original API: Original means progress-only
// merge to a second ZIP, while Crownless means an ordinary live import.
const DirectOriginal Operation = "direct-original"

const (
	Original       Target = "ttzl"
	Crownless      Target = "crownless"
	MaxEntries            = 256
	MaxFileSize           = 32 << 20
	MaxTotalSize          = 128 << 20
	MaxArchiveSize        = MaxTotalSize + 1<<20
)

var (
	ErrRunning    = errors.New("游戏正在运行，请先退出游戏再操作存档")
	ErrStale      = errors.New("预览后存档已改变，请重新预览；原存档未改动")
	ErrExportOnly = errors.New("二创进度导回原版只能预览后另存完整 ZIP，不能直接覆盖原版存档")
	ErrPending    = errors.New("发现未完成的存档事务，请先恢复后再启动游戏或重新预览")
)

type Options struct {
	BackupDir string
	IsRunning func(Target) bool
}

type Manager struct {
	mu      sync.Mutex
	options Options
	// Test-only fault seam; never exposed through the public API.
	afterOperation func(int) error
}

type ImportRequest struct {
	Destination Target
	Operation   Operation
	// Optional UI source contract. Identification uses save contents, never the
	// archive filename. DirectOriginal always requires an original source.
	ExpectedSource Target
	ProfileDir     string
	ZIP            []byte
	OriginalZIP    []byte
	// Required only for Original progress export. Bind to a verified target APK or an explicit
	// supported-version choice; the ZIP header cannot identify the game edition.
	OriginalCatalog Catalog
}

type FileChange struct {
	Name   string `json:"name"`
	Action string `json:"action"`
	Bytes  int    `json:"bytes"`
}

type MergeSummary struct {
	Added    int  `json:"added"`
	Improved int  `json:"improved"`
	Unlocked int  `json:"unlocked"`
	Chapters int  `json:"chapters"`
	Ignored  int  `json:"ignored"`
	Changed  bool `json:"changed"`
}

type Preview struct {
	Destination   Target        `json:"destination"`
	Operation     Operation     `json:"operation,omitempty"`
	Source        Target        `json:"source"`
	FullArchive   bool          `json:"fullArchive"`
	SourceSHA256  string        `json:"sourceSHA256"`
	Files         []FileChange  `json:"files"`
	Ignored       []string      `json:"ignored"`
	Warnings      []string      `json:"warnings"`
	Summary       string        `json:"summary"`
	DeviceRebound bool          `json:"deviceRebound"`
	TestProfile   bool          `json:"testProfile"`
	ExportOnly    bool          `json:"exportOnly"`
	Merge         *MergeSummary `json:"merge,omitempty"`
	Catalog       Catalog       `json:"catalog,omitempty"`
}

// A Plan owns immutable copies of input data and the target snapshot. Changing
// its public Preview does not change the operation authorized by Apply.
type Plan struct {
	Preview    Preview `json:"preview"`
	owner      *Manager
	target     Target
	dir        string
	before     map[string][]byte
	after      map[string][]byte
	remove     []string
	merged     []byte
	exportOnly bool
	consumed   bool
}

type Backup struct {
	ID        string `json:"id"`
	Target    Target `json:"target"`
	CreatedAt string `json:"createdAt"`
	Reason    string `json:"reason"`
	Files     int    `json:"files"`
	Bytes     int64  `json:"bytes"`
}

const (
	headquarters       = "headquarter.sav"
	headquartersBackup = "headquarter.bak"
	uuidFile           = "uuid.sav"
	difficultyFile     = "cw-difficulty2918.dat"
	testProfile        = "crownless_test_profile150.cfg"
	testMarker         = "CROWNLESS_PERSONAL_TEST_PROFILE_V1\n"
)

var profileSidecars = []string{
	"skin_stats.sav", "museum_stats.sav", "general_stars.sav", "commander_ability.sav",
	"senate_biography.sav", "senate_arena.sav", "senate_mail.sav", "senate_missions.sav",
	"rogue_journey.sav", "skin_luck.sav", "skin_luck_hq.sav", "crownless_skillpos99.bin",
	"files/ew6_buff_state_v1.dat", "files/ew6_buff_state_v1.dat.tmp",
}

func validTarget(t Target) bool { return t == Original || t == Crownless }
