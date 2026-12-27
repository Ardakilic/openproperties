// Package reconcile contains the pure planner and the sync engine that
// reconciles desired model settings against Open WebUI.
package reconcile

import (
	"github.com/Ardakilic/openproperties/internal/providers"
	"github.com/Ardakilic/openproperties/internal/store"
)

// Owned control constants.
const (
	ControlKey      = "catalogThinking"
	ControlLabel    = "Thinking"
	ControlPath     = "params.model_controls.catalogThinking"
	DescriptionPath = "meta.description"
	VisionPath      = "meta.capabilities.vision"
	CompactionPath  = "params.compact_token_threshold"
)

// Owned paths recorded in managed_json.
const (
	OwnedControl     = ControlPath
	OwnedDescription = DescriptionPath
	OwnedVision      = VisionPath
	OwnedCompaction  = CompactionPath
)

// Action is the planned action for a model.
type Action string

// Actions.
const (
	ActionNone     Action = "none"
	ActionCreate   Action = "create"
	ActionUpdate   Action = "update"
	ActionSkip     Action = "skip"
	ActionConflict Action = "conflict"
	ActionStale    Action = "stale"
)

// Status values for the run report.
const (
	StatusSynced   = "synced"
	StatusPartial  = "partial"
	StatusSkipped  = "skipped"
	StatusConflict = "conflict"
	StatusStale    = "stale"
	StatusError    = "error"
)

// Policy controls allowlisting and write caps.
type Policy struct {
	Apply           bool
	ApplyAllowlist  map[string]bool
	ApplyAllMapped  bool
	MaxWritesPerRun int
	MassChangeMin   int
	MassChangeRatio float64
}

// DefaultMassChangeMin is the minimum previously owned models losing an option
// before the mass-change guard applies.
const DefaultMassChangeMin = 5

// DefaultMassChangeRatio is the fraction of previously owned models that must
// lose an option/control in one pass to trigger the guard.
const DefaultMassChangeRatio = 0.5

// Features mirrors config.Features for the planner.
type Features struct {
	ReasoningControls            bool
	ContextDescriptionIfEmpty    bool
	ContextHelpOnManagedControls bool
	RequireNativeContextDisplay  bool
	ManageVision                 bool
	ManageCompaction             bool
	ReplyReserve                 int
	SafetyMargin                 int
	CompactionGlobalCap          int
}

// Input is the planner input for one model.
type Input struct {
	Instance       string
	ConnectionKey  string
	UpstreamID     string
	OWUIID         string
	ModelName      string
	Spec           providers.ConnectionSpec
	Row            any // *owui.LiveModel raw (for saved description etc.)
	Name           string
	HasSaved       bool
	Saved          *SavedRecord
	Facts          providers.ModelFacts
	Prev           *store.Row
	Now            int64
	Policy         Policy
	Features       Features
	GlobalDefaults map[string]any
	// CatalogStatus notes catalog availability for provenance.
	CatalogStatus string
}

// SavedRecord is the subset of a saved Open WebUI record the planner needs.
type SavedRecord struct {
	ID          string
	BaseModelID *string
	Name        string
	IsActive    bool
	Params      map[string]any
	Meta        map[string]any
	UpdatedAt   int64
	WriteAccess *bool
	HasParams   bool
}

// PlannedField is one owned field decision.
type PlannedField struct {
	Path        string
	Desired     any
	Present     bool
	Current     any
	HasCurrent  bool
	Action      Action
	Reason      string
	Original    store.OriginalValue
	LastApplied any
	Source      string
	Verified    bool
}

// Decision is the planner output for one model.
type Decision struct {
	OWUIID          string
	ConnectionKey   string
	UpstreamID      string
	Action          Action
	Status          string
	Reasons         []string
	Control         *providers.Control
	Description     string
	ControlHelpText string
	Vision          *bool
	Compaction      *int
	Managed         map[string]store.ManagedEntry
	Fields          []PlannedField
	RemovesOption   bool
	RemovesControl  bool
	NativeMeter     bool
	NeedsCatalog    bool
	Notes           []string
	PayloadUpdate   bool
	WriteAllowed    bool
}

// Summary counts for a run.
type Summary struct {
	Discovered int  `json:"discovered"`
	Matched    int  `json:"matched"`
	Changed    int  `json:"changed"`
	Skipped    int  `json:"skipped"`
	Conflicted int  `json:"conflicted"`
	Stale      int  `json:"stale"`
	Unresolved int  `json:"unresolved"`
	Failed     int  `json:"failed"`
	Partial    int  `json:"partial"`
	Writes     int  `json:"writes"`
	Creates    int  `json:"creates"`
	Updates    int  `json:"updates"`
	DryRun     bool `json:"dry_run"`
}
