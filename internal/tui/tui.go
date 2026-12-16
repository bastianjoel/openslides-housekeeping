// Package tui implements the interactive Bubble Tea v2 interface of the
// housekeeping tool.
package tui

import (
	"context"
	"fmt"
	"os"
	"time"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/askpass"
	"github.com/OpenSlides/openslides-housekeeping/internal/dockerreg"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// Run starts the interactive TUI and blocks until the user exits or ctx is
// cancelled.
func Run(ctx context.Context, eng *housekeeping.Engine) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var sendFn func(tea.Msg)
	// The Docker tab only exists when dockerd is configured with registry
	// mirrors; a malformed daemon.json is reported but does not block the
	// other tabs.
	mirrors, mirrorErr := dockerreg.LoadMirrors(dockerreg.DefaultDaemonConfigPath)
	if mirrorErr != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", mirrorErr)
	}
	deps := Deps{
		Ctx:     runCtx,
		Eng:     eng,
		Cfg:     eng.GitHub().Cfg(),
		Mirrors: mirrors,
		Send: func(msg tea.Msg) {
			if sendFn != nil {
				sendFn(msg)
			}
		},
	}

	// Feed every GitHub API request into the activity log.
	eng.GitHub().SetRequestObserver(func(ev ghserv.RequestEvent) {
		deps.Send(logRequestMsg{ev: ev})
	})

	// Route SSH passphrase prompts from git subprocesses into the UI.
	stopAskpass, err := askpass.Serve(func(prompt string) (string, error) {
		reply := make(chan string, 1)
		deps.Send(askpassPromptMsg{prompt: prompt, reply: reply})
		select {
		case answer := <-reply:
			return answer, nil
		case <-runCtx.Done():
			return "", runCtx.Err()
		case <-time.After(5 * time.Minute):
			return "", fmt.Errorf("no answer to the passphrase prompt within 5 minutes")
		}
	})
	if err != nil {
		return fmt.Errorf("start ssh passphrase prompt service: %w", err)
	}
	defer stopAskpass()

	m := newRootModel(deps)
	p := tea.NewProgram(m, tea.WithContext(runCtx))
	sendFn = p.Send

	if _, err := p.Run(); err != nil {
		return fmt.Errorf("tui: %w", err)
	}
	return nil
}
