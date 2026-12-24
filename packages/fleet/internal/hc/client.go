// Package hc wraps the herdr-core (`hc`) CLI JSON interface.
package hc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
)

// Runner executes `hc` (or a test double) and separates stdout and stderr.
type Runner interface {
	Run(ctx context.Context, dir string, args ...string) (stdout, stderr []byte, exitCode int, err error)
}

// StdinRunner is an optional Runner extension that supplies stdin bytes.
type StdinRunner interface {
	RunWithInput(ctx context.Context, dir string, stdin []byte, args ...string) (stdout, stderr []byte, exitCode int, err error)
}

// ExecRunner invokes a binary from PATH using os/exec.
type ExecRunner struct {
	Binary string
}

// Run executes the configured binary (default "hc") with args in dir.
func (r ExecRunner) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	return r.RunWithInput(ctx, dir, nil, args...)
}

// RunWithInput executes the configured binary with stdin, args, and dir.
func (r ExecRunner) RunWithInput(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, []byte, int, error) {
	bin := r.Binary
	if bin == "" {
		bin = "hc"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), stderr.Bytes(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.Bytes(), stderr.Bytes(), exitErr.ExitCode(), nil
	}
	return stdout.Bytes(), stderr.Bytes(), -1, fmt.Errorf("exec %s: %w", bin, err)
}

// FirstMessage reflects hc's launch task delivery state.
type FirstMessage struct {
	Sent   bool   `json:"sent"`
	Reason string `json:"reason"`
}

// Foreground describes the foreground process running in a terminal.
type Foreground struct {
	Name string   `json:"name"`
	PID  int      `json:"pid"`
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
}

// Status describes the terminal status metadata reported by hc.
// `hc ls --json` emits a string (e.g. "working"), while `hc get --json`
// emits an object ({"app":..., "state":..., "title":...}).
type Status struct {
	App   string `json:"app"`
	State string `json:"state"`
	Title string `json:"title"`
}

// UnmarshalJSON accepts null, a JSON string (mapped to State), or a JSON object.
func (s *Status) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var state string
		if err := json.Unmarshal(trimmed, &state); err != nil {
			return fmt.Errorf("parse status string: %w", err)
		}
		s.State = state
		return nil
	}
	if trimmed[0] == '{' {
		type statusAlias Status
		var obj statusAlias
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return fmt.Errorf("parse status object: %w", err)
		}
		*s = Status(obj)
		return nil
	}
	return fmt.Errorf("status: expected string, object, or null, got %s", string(trimmed))
}

// Terminal represents a single terminal returned by `hc ls` or `hc get`.
type Terminal struct {
	Address       string            `json:"address"`
	Name          string            `json:"name"`
	State         string            `json:"state"`
	Parent        string            `json:"parent"`
	DieWithParent *bool             `json:"die_with_parent,omitempty"`
	Cwd           string            `json:"cwd"`
	Template      string            `json:"template"`
	Agent         string            `json:"agent,omitempty"`
	Turn          int               `json:"turn,omitempty"`
	CreatedMS     int64             `json:"created_ms"`
	PID           int               `json:"pid"`
	Foreground    *Foreground       `json:"foreground"`
	Status        *Status           `json:"status"`
	Labels        map[string]string `json:"labels"`
	FirstMessage  *FirstMessage     `json:"first_message"`
}

// DiesWithParent reports whether hc will terminate this terminal when its parent ends.
func (t Terminal) DiesWithParent() bool {
	return t.DieWithParent != nil && *t.DieWithParent
}

// Template represents an installed herdr-core template.
type Template struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ServerStatus represents the output of `hc server status --json`.
type ServerStatus struct {
	Version string `json:"version"`
}

// RunOptions configures `hc run --bg --json`.
type RunOptions struct {
	Name          string
	Cwd           string
	On            string
	Parent        string
	NoParent      bool
	OutliveParent bool
	Labels        []string
	Template      string
	Task          string
}

// CommandOptions configures `hc run --bg --json ... -- <argv...>` for a raw
// non-LLM command terminal.
type CommandOptions struct {
	Name          string
	Cwd           string
	On            string
	Parent        string
	NoParent      bool
	OutliveParent bool
	Labels        []string
	Argv          []string
}

// Client provides typed access to `hc` subcommands.
type Client struct {
	runner Runner
	rpcID  atomic.Int64
}

// New returns a Client backed by runner (or ExecRunner{"hc"} when nil).
func New(runner Runner) *Client {
	if runner == nil {
		runner = ExecRunner{Binary: "hc"}
	}
	return &Client{runner: runner}
}

func (c *Client) nextRPCID() int64 {
	return c.rpcID.Add(1)
}

func (c *Client) call(ctx context.Context, args ...string) ([]byte, error) {
	stdout, stderr, code, err := c.runner.Run(ctx, "", args...)
	if err != nil {
		return nil, fmt.Errorf("hc %s: %w", strings.Join(args, " "), err)
	}
	if code != 0 {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(stdout))
		}
		if msg == "" {
			return nil, fmt.Errorf("hc %s failed with exit code %d", args[0], code)
		}
		return nil, fmt.Errorf("hc %s: %s", args[0], msg)
	}
	return stdout, nil
}

func (c *Client) callWithInput(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	sr, ok := c.runner.(StdinRunner)
	if !ok {
		return nil, fmt.Errorf("hc %s: runner does not support stdin input", strings.Join(args, " "))
	}
	stdout, stderr, code, err := sr.RunWithInput(ctx, "", stdin, args...)
	if err != nil {
		return nil, fmt.Errorf("hc %s: %w", strings.Join(args, " "), err)
	}
	if code != 0 {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(stdout))
		}
		if msg == "" {
			return nil, fmt.Errorf("hc %s failed with exit code %d", args[0], code)
		}
		return nil, fmt.Errorf("hc %s: %s", args[0], msg)
	}
	return stdout, nil
}

// ServerStatus queries the running herdr-core server.
func (c *Client) ServerStatus(ctx context.Context) (ServerStatus, error) {
	out, err := c.call(ctx, "server", "status", "--json")
	if err != nil {
		return ServerStatus{}, err
	}
	var status ServerStatus
	if err := json.Unmarshal(out, &status); err != nil {
		return ServerStatus{}, fmt.Errorf("parse server status: %w", err)
	}
	return status, nil
}

// Templates returns the installed herdr-core templates.
func (c *Client) Templates(ctx context.Context) ([]Template, error) {
	out, err := c.call(ctx, "templates", "--json")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Templates []Template `json:"templates"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	if doc.Templates == nil {
		return []Template{}, nil
	}
	return doc.Templates, nil
}

// List returns live terminals (or all terminals when includeAll is true).
func (c *Client) List(ctx context.Context, includeAll bool) ([]Terminal, error) {
	args := []string{"ls", "--json"}
	if includeAll {
		args = append(args, "--all")
	}
	out, err := c.call(ctx, args...)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Terminals []Terminal `json:"terminals"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("parse terminal list: %w", err)
	}
	if doc.Terminals == nil {
		return []Terminal{}, nil
	}
	return doc.Terminals, nil
}

// Get returns the full terminal record as a typed struct and raw JSON bytes.
func (c *Client) Get(ctx context.Context, target string) (Terminal, []byte, error) {
	out, err := c.call(ctx, "get", target, "--json")
	if err != nil {
		return Terminal{}, nil, err
	}
	var term Terminal
	if err := json.Unmarshal(out, &term); err != nil {
		return Terminal{}, out, fmt.Errorf("parse terminal %s: %w", target, err)
	}
	if term.Labels == nil {
		term.Labels = map[string]string{}
	}
	return term, out, nil
}

// Run starts a background template terminal with atomic labels.
func (c *Client) Run(ctx context.Context, opts RunOptions) (Terminal, error) {
	args := []string{"run", "--bg", "--json"}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	for _, lbl := range opts.Labels {
		args = append(args, "--label", lbl)
	}
	if opts.Cwd != "" {
		args = append(args, "--cwd", opts.Cwd)
	}
	if opts.On != "" {
		args = append(args, "--on", opts.On)
	}
	if opts.NoParent {
		args = append(args, "--no-parent")
	} else if opts.Parent != "" {
		args = append(args, "--parent", opts.Parent)
	}
	if opts.OutliveParent {
		args = append(args, "--outlive-parent")
	}
	args = append(args, opts.Template, opts.Task)

	out, err := c.call(ctx, args...)
	if err != nil {
		return Terminal{}, err
	}
	var term Terminal
	if err := json.Unmarshal(out, &term); err != nil {
		return Terminal{}, fmt.Errorf("parse run response: %w", err)
	}
	if term.Labels == nil {
		term.Labels = map[string]string{}
	}
	return term, nil
}

// StartCommand starts a raw non-LLM command in a background terminal via
// `hc run --bg --json ... -- <argv...>`.
func (c *Client) StartCommand(ctx context.Context, opts CommandOptions) (Terminal, error) {
	if len(opts.Argv) == 0 {
		return Terminal{}, errors.New("hc start command: empty argv")
	}
	args := []string{"run", "--bg", "--json"}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	for _, lbl := range opts.Labels {
		args = append(args, "--label", lbl)
	}
	if opts.Cwd != "" {
		args = append(args, "--cwd", opts.Cwd)
	}
	if opts.On != "" {
		args = append(args, "--on", opts.On)
	}
	if opts.NoParent {
		args = append(args, "--no-parent")
	} else if opts.Parent != "" {
		args = append(args, "--parent", opts.Parent)
	}
	if opts.OutliveParent {
		args = append(args, "--outlive-parent")
	}
	args = append(args, "--")
	args = append(args, opts.Argv...)

	out, err := c.call(ctx, args...)
	if err != nil {
		return Terminal{}, err
	}
	var term Terminal
	if err := json.Unmarshal(out, &term); err != nil {
		return Terminal{}, fmt.Errorf("parse start command response: %w", err)
	}
	if term.Labels == nil {
		term.Labels = map[string]string{}
	}
	return term, nil
}

// Send pastes message into target and presses enter.
func (c *Client) Send(ctx context.Context, target, message string) error {
	_, err := c.call(ctx, "send", target, message)
	return err
}

// Read returns target's screen output, optionally limited to lines.
func (c *Client) Read(ctx context.Context, target string, lines int) (string, error) {
	args := []string{"read", target}
	if lines > 0 {
		args = append(args, "--lines", strconv.Itoa(lines))
	}
	out, err := c.call(ctx, args...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// Interrupt stops target's current turn.
func (c *Client) Interrupt(ctx context.Context, target string) error {
	_, err := c.call(ctx, "interrupt", target)
	return err
}

// Kill terminates target's program.
func (c *Client) Kill(ctx context.Context, target string) error {
	_, err := c.call(ctx, "kill", target)
	return err
}

// Remove forgets a finished terminal.
func (c *Client) Remove(ctx context.Context, target string) error {
	_, err := c.call(ctx, "rm", target)
	return err
}

// Label sets or removes (key=) labels on an existing terminal.
func (c *Client) Label(ctx context.Context, target string, labels ...string) error {
	if len(labels) == 0 {
		return nil
	}
	args := append([]string{"label", target}, labels...)
	_, err := c.call(ctx, args...)
	return err
}

// Wait forwards arguments directly to `hc wait`.
func (c *Client) Wait(ctx context.Context, args ...string) (string, error) {
	full := append([]string{"wait"}, args...)
	out, err := c.call(ctx, full...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
