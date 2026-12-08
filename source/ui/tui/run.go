package tui

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"
)

// Run launches the interactive Bubble Tea program for either 3-tab `andon auto`
// or 2-tab read-only `andon board`.
func Run(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Context == nil {
		opts.Context = ctx
	}

	programOpts := []tea.ProgramOption{
		tea.WithContext(ctx),
	}
	if opts.AltScreen == nil || *opts.AltScreen {
		programOpts = append(programOpts, tea.WithAltScreen())
	}
	if opts.Input != nil {
		programOpts = append(programOpts, tea.WithInput(opts.Input))
	}
	if opts.Output != nil {
		programOpts = append(programOpts, tea.WithOutput(opts.Output))
	}

	m := NewModel(opts)
	defer m.Close()

	p := tea.NewProgram(m, programOpts...)
	_, err := p.Run()
	return err
}
