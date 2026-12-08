package tui

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"
)

// Run launches the interactive read-only Data board Bubble Tea program.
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

	p := tea.NewProgram(NewModel(opts), programOpts...)
	_, err := p.Run()
	return err
}
