// Package action holds the action model (fixed YAML actions and ad-hoc
// submissions), validation, parameter handling and the approval hashes.
package action

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"time"
)

// Category classifies what a part changes.
type Category string

// Categories, ordered from least to most strict.
const (
	Safe         Category = "safe"
	Reversible   Category = "reversible"
	Irreversible Category = "irreversible"
)

// Valid reports whether c is a known category.
func (c Category) Valid() bool { return c == Safe || c == Reversible || c == Irreversible }

func (c Category) rank() int {
	switch c {
	case Reversible:
		return 1
	case Irreversible:
		return 2
	}
	return 0
}

// Strictest returns the strictest of the given categories.
func Strictest(cs ...Category) Category {
	out := Safe
	for _, c := range cs {
		if c.rank() > out.rank() {
			out = c
		}
	}
	return out
}

// Kinds of actions.
const (
	KindFixed = "fixed"
	KindAdhoc = "adhoc"
	// KindRevert is a run that undoes a finished run: its parts are the
	// stored revert steps of that run, with their tests. It is created by the
	// engine, never submitted or loaded.
	KindRevert = "revert"
)

// Approval modes.
const (
	ApprovalRequired = "required"
	ApprovalNone     = "none"
	ApprovalDisabled = "disabled"
)

// Script is a test script with retry settings.
type Script struct {
	Run      string   `yaml:"run" json:"run"`
	Retries  int      `yaml:"retries,omitempty" json:"retries,omitempty"`
	Interval Duration `yaml:"interval,omitempty" json:"interval,omitempty"`
	Timeout  Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// Step is a revert or backup step: a script plus its own test.
type Step struct {
	Run     string   `yaml:"run" json:"run"`
	Timeout Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Test    *Script  `yaml:"test,omitempty" json:"test,omitempty"`
}

// Part is one step of an action.
type Part struct {
	ID       string   `yaml:"id" json:"id"`
	Title    string   `yaml:"title" json:"title"`
	Purpose  string   `yaml:"purpose" json:"purpose"`
	Category Category `yaml:"category" json:"category"`
	Executor string   `yaml:"executor" json:"executor"`
	Language string   `yaml:"language" json:"language"`
	Targets  []string `yaml:"targets,omitempty" json:"targets,omitempty"`
	Inputs   []string `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Outputs  []string `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	Timeout  Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Code     string   `yaml:"code" json:"code"`
	Precheck string   `yaml:"precheck,omitempty" json:"precheck,omitempty"`
	Test     *Script  `yaml:"test,omitempty" json:"test,omitempty"`
	Revert   *Step    `yaml:"revert,omitempty" json:"revert,omitempty"`
	Backup   *Step    `yaml:"backup,omitempty" json:"backup,omitempty"`
	DryRun   *bool    `yaml:"dry_run,omitempty" json:"dry_run,omitempty"`
	// RestartsApprok says that the code of this part restarts approk itself
	// (for example "docker restart approk" on an ssh target). approk then
	// does not end the run when it is stopped during this part: the run
	// waits for the restart and continues with the test of the part. The
	// field is part of the approval: an approver sees it and it is bound by
	// the binding hash.
	RestartsApprok bool `yaml:"restarts_approk,omitempty" json:"restarts_approk,omitempty"`
}

// Scripts returns the code of the part and of its precheck, test, revert,
// backup and their tests, in that order; absent scripts are left out.
func (p Part) Scripts() []string {
	var out []string
	add := func(s string) {
		if s != "" {
			out = append(out, s)
		}
	}
	add(p.Code)
	add(p.Precheck)
	if p.Test != nil {
		add(p.Test.Run)
	}
	for _, st := range []*Step{p.Revert, p.Backup} {
		if st != nil {
			add(st.Run)
			if st.Test != nil {
				add(st.Test.Run)
			}
		}
	}
	return out
}

// DryRunEnabled reports whether the part runs in a dry run. Only an explicit
// dry_run: true turns it on: a dry run executes the code before anybody has
// approved it, and only its author knows whether it reads APPROK_DRY_RUN.
func (p Part) DryRunEnabled() bool { return p.DryRun != nil && *p.DryRun }

// AnyDryRun reports whether at least one part runs in a dry run.
func (a *Action) AnyDryRun() bool { return slices.ContainsFunc(a.Parts, Part.DryRunEnabled) }

// Param defines a typed parameter of a fixed action.
type Param struct {
	Name        string   `yaml:"name" json:"name"`
	Type        string   `yaml:"type" json:"type"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Required    bool     `yaml:"required,omitempty" json:"required,omitempty"`
	Default     any      `yaml:"default,omitempty" json:"default,omitempty"`
	Secret      bool     `yaml:"secret,omitempty" json:"secret,omitempty"`
	Pattern     string   `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	MinLen      *int     `yaml:"min_len,omitempty" json:"min_len,omitempty"`
	MaxLen      *int     `yaml:"max_len,omitempty" json:"max_len,omitempty"`
	Min         *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max         *float64 `yaml:"max,omitempty" json:"max,omitempty"`
	Values      []string `yaml:"values,omitempty" json:"values,omitempty"`
}

// UnmarshalJSON reads a default of plain digits from 2^53 on as an int64, so a
// stored definition keeps the exact number, and with it its Version. Every
// other default is what encoding/json makes of it.
func (p *Param) UnmarshalJSON(b []byte) error {
	type plain Param // without this method
	if err := json.Unmarshal(b, (*plain)(p)); err != nil {
		return err
	}
	if f, ok := p.Default.(float64); !ok || math.Abs(f) < maxExactFloat {
		return nil
	}
	var raw struct {
		Default json.RawMessage `json:"default"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if i, err := strconv.ParseInt(string(raw.Default), 10, 64); err == nil {
		p.Default = i
	}
	return nil
}

// RateLimit allows at most Max runs per Per.
type RateLimit struct {
	Max int      `yaml:"max" json:"max"`
	Per Duration `yaml:"per" json:"per"`
}

// File is an auxiliary file shipped with an action. It does not count as
// code, but it is shown in the approval view and is part of the code hash.
type File struct {
	Name string `yaml:"name" json:"name"`
	// Path (YAML only) is relative to the action file.
	Path string `yaml:"path,omitempty" json:"-"`
	// Content is UTF-8 text; ContentBase64 is used for binary data.
	Content       string `yaml:"content,omitempty" json:"content,omitempty"`
	ContentBase64 string `yaml:"content_base64,omitempty" json:"content_base64,omitempty"`
}

// MCPOptions controls how an action is exposed over MCP.
type MCPOptions struct {
	Expose *bool `yaml:"expose,omitempty" json:"expose,omitempty"`
}

// Action is a named sequence of parts (at most Options.MaxParts).
type Action struct {
	ID          string            `yaml:"id" json:"id"`
	Title       string            `yaml:"title" json:"title"`
	Description string            `yaml:"description,omitempty" json:"description,omitempty"`
	Group       string            `yaml:"group,omitempty" json:"group,omitempty"`
	Kind        string            `yaml:"-" json:"kind"`
	Approval    string            `yaml:"approval,omitempty" json:"approval,omitempty"`
	Params      []Param           `yaml:"params,omitempty" json:"params,omitempty"`
	Parts       []Part            `yaml:"parts" json:"parts"`
	RateLimit   *RateLimit        `yaml:"rate_limit,omitempty" json:"rate_limit,omitempty"`
	Cooldown    Duration          `yaml:"cooldown,omitempty" json:"cooldown,omitempty"`
	MCP         *MCPOptions       `yaml:"mcp,omitempty" json:"mcp,omitempty"`
	Env         map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Files       []File            `yaml:"files,omitempty" json:"files,omitempty"`
	// ApprovalUntil ends the standing approval of `approval: none`: from this
	// moment on a request needs an approval again, as with `required`. It is
	// part of the definition (and of Version), so a saved action needs a new
	// storage review to change it. Only valid with `approval: none`; zero
	// means no end.
	ApprovalUntil time.Time `yaml:"approval_until,omitempty" json:"approval_until,omitzero"`
	// Status lists the live status probes shown next to the action, as
	// "alias/probe" of the executor configuration. Only YAML actions have
	// them; they are not part of the approved code and not of Version.
	Status []string `yaml:"status,omitempty" json:"status,omitempty"`
	// Display says what the pages and push messages show first for a run. It
	// is part of the definition and of Version.
	Display *Display `yaml:"display,omitempty" json:"display,omitempty"`
	// Version is a hash over the canonical definition (set by Validate).
	Version string `yaml:"-" json:"version,omitempty"`
	// Source is "yaml" or "saved" for fixed actions; VersionNo is the
	// version number of a saved action. Both are set by the engine and
	// are not part of Version.
	Source    string `yaml:"-" json:"source,omitempty"`
	VersionNo int    `yaml:"-" json:"version_no,omitempty"`
}

// NoApprovalAt reports whether a request for the action at t runs without an
// approval: `approval: none` and the window `approval_until` has not ended.
// A revocation (a person ended the standing approval) is not known here; the
// engine adds it.
func (a *Action) NoApprovalAt(t time.Time) bool {
	return a.Approval == ApprovalNone && (a.ApprovalUntil.IsZero() || t.Before(a.ApprovalUntil))
}

// MaxStatusProbes is the most probes one action can show.
const MaxStatusProbes = 6

// Sources of fixed actions.
const (
	SourceYAML  = "yaml"
	SourceSaved = "saved"
)

// Category returns the strictest category of the action's parts.
func (a *Action) Category() Category {
	cs := make([]Category, len(a.Parts))
	for i, p := range a.Parts {
		cs[i] = p.Category
	}
	return Strictest(cs...)
}

// SecretParams returns the names of secret parameters.
func (a *Action) SecretParams() map[string]bool {
	out := map[string]bool{}
	for _, p := range a.Params {
		if p.Secret {
			out[p.Name] = true
		}
	}
	return out
}

// Submission is the ad-hoc submission format (REST POST /runs).
type Submission struct {
	Title  string            `json:"title"`
	Reason string            `json:"reason"`
	Ticket string            `json:"ticket"`
	Params map[string]string `json:"params"`
	Parts  []Part            `json:"parts"`
	Files  []File            `json:"files"`
	DryRun bool              `json:"dry_run"`
	// ApprovalTTL optionally shortens the time to live of the approval of
	// this request, for example "15m". It cannot exceed approvals.ttl.
	ApprovalTTL string `json:"approval_ttl"`
	// DocumentID optionally names a shared document for the approver.
	DocumentID string `json:"document_id"`
}

// ToAction converts a submission into an ad-hoc action with the given ID.
// Ad-hoc parameters are untyped strings; every submitted name becomes an
// optional string parameter so it can be referenced in targets.
func (s *Submission) ToAction(id string) *Action {
	a := &Action{
		ID:       id,
		Title:    s.Title,
		Kind:     KindAdhoc,
		Approval: ApprovalRequired,
		Parts:    s.Parts,
		Files:    s.Files,
	}
	for name := range s.Params {
		a.Params = append(a.Params, Param{Name: name, Type: "string"})
	}
	sortParams(a.Params)
	return a
}
