package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

type exchange struct{ Question, Answer string }
type session struct {
	cfg         providers.Config
	key         string
	tools       []providers.Function
	out         io.Writer
	history     []exchange
	interrupted string
	pending     []string
}

func (s *session) prompt(question string) string {
	if len(s.history) == 0 {
		return question
	}
	b, _ := json.Marshal(s.history)
	return "Previous exchanges (JSON):\n" + string(b) + "\nCurrent question:\n" + question
}

func (s *session) chat(lines <-chan string, signals <-chan os.Signal) error {
	fmt.Fprintf(s.out, "Go project | %s | /model NAME  /clear  /resume  /quit\nType while running to steer. Ctrl+C stops the current request.\n", clean(s.cfg.Model))
	for {
		fmt.Fprint(s.out, "\n> ")
		var text string
		if len(s.pending) > 0 {
			text, s.pending = s.pending[0], s.pending[1:]
		} else {
			select {
			case <-signals:
				return nil
			case line, ok := <-lines:
				if !ok {
					return nil
				}
				text = strings.TrimSpace(line)
			}
		}
		switch {
		case text == "":
			continue
		case text == "/quit":
			return nil
		case text == "/clear":
			s.history = nil
			s.interrupted = ""
			continue
		case strings.HasPrefix(text, "/model "):
			s.cfg.Model = strings.TrimSpace(strings.TrimPrefix(text, "/model "))
			fmt.Fprintln(s.out, "Model: "+clean(s.cfg.Model))
			continue
		case text == "/resume":
			if s.interrupted == "" {
				fmt.Fprintln(s.out, "No interrupted question.")
				continue
			}
			text = s.interrupted
		case strings.HasPrefix(text, "/"):
			fmt.Fprintln(s.out, "Use /model NAME, /clear, /resume or /quit.")
			continue
		}
		quit, err := s.turn(text, lines, signals)
		if quit {
			return nil
		}
		if err != nil {
			fmt.Fprintln(s.out, clean(err.Error()))
		}
	}
}

func (s *session) turn(question string, lines <-chan string, signals <-chan os.Signal) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg := s.cfg
	var preview strings.Builder
	cfg.OnText = func(part string) error {
		preview.WriteString(part)
		_, err := fmt.Fprint(s.out, clean(part))
		return err
	}
	agent, err := providers.NewAgent(cfg, s.key, s.tools...)
	if err != nil {
		return false, err
	}
	agent.MaxParallelReads = 3
	agent.IsIndependentRead = independent
	steer := make(chan string, 8)
	type completion struct {
		r   agents.Result
		err error
	}
	done := make(chan completion, 1)
	prompt := s.prompt(question)
	go func() {
		r, err := agent.RunWith(ctx, prompt, progress(s.out, steer))
		done <- completion{r, err}
	}()
	quit := false
	for {
		select {
		case <-signals:
			cancel()
		case line, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			line = strings.TrimSpace(line)
			switch line {
			case "/quit":
				quit = true
				cancel()
			case "/stop":
				cancel()
			case "":
				continue
			default:
				// Preserve submission order across the last token of a turn.
				if len(s.pending) > 0 || strings.HasPrefix(line, "/") || ctx.Err() != nil {
					s.pending = append(s.pending, line)
					continue
				}
				select {
				case steer <- line:
				default:
					s.pending = append(s.pending, line)
				}
			}
		case result := <-done:
			if preview.Len() > 0 {
				fmt.Fprintln(s.out)
			}
			if quit {
				return true, nil
			}
			for _, in := range result.r.Inputs {
				question += "\nCorrection: " + in.Text
			}
			var unused []string
			close(steer)
			for line := range steer {
				unused = append(unused, line)
			}
			if errors.Is(result.err, context.Canceled) || errors.Is(result.err, context.DeadlineExceeded) {
				for _, line := range unused {
					question += "\nCorrection: " + line
				}
				s.interrupted = question
				fmt.Fprintln(s.out, "Stopped. /resume runs the interrupted question again.")
				return false, nil
			}
			s.pending = append(unused, s.pending...)
			if result.err != nil {
				return false, result.err
			}
			s.interrupted = ""
			text := result.r.Text
			if !strings.HasSuffix(preview.String(), text) {
				fmt.Fprintln(s.out, clean(text))
			}
			s.history = append(s.history, exchange{bounded(question), bounded(text)})
			if len(s.history) > 4 {
				s.history = s.history[1:]
			}
			return false, nil
		}
	}
}

func bounded(s string) string {
	r := []rune(s)
	if len(r) > 4096 {
		return string(r[:4096]) + "…"
	}
	return s
}
