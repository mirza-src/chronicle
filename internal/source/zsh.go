package source

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mirza-src/chronicle/internal/session"
)

// Zsh reads ~/.zsh_history (EXTENDED_HISTORY lines; older plain lines have
// no time and are skipped). Each machine-day becomes one context session:
// it is never assigned to an effort itself, but commands from it are shown
// alongside the AI sessions they happened during. Zsh records no working
// directory.
type Zsh struct{}

func (Zsh) Name() string { return "zsh" }

// SourceContext marks sources that only provide context.
func IsContext(source string) bool { return source == "zsh" }

func (z Zsh) Scan(ctx context.Context, home, machine string, sink Sink) error {
	path := filepath.Join(home, ".zsh_history")
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

	days := map[string]*session.Session{}
	var order []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var cur *session.Message
	for sc.Scan() {
		line := sc.Text()
		if cur != nil { // continuation of a multi-line command
			cur.Text += "\n" + strings.TrimSuffix(line, "\\")
			if !strings.HasSuffix(line, "\\") {
				cur = nil
			}
			continue
		}
		// ": <epoch>:<duration>;<command>"
		if !strings.HasPrefix(line, ": ") {
			continue
		}
		semi := strings.IndexByte(line, ';')
		if semi < 0 {
			continue
		}
		meta := strings.SplitN(line[2:semi], ":", 2)
		epoch, err := strconv.ParseInt(meta[0], 10, 64)
		if err != nil {
			continue
		}
		ts := time.Unix(epoch, 0)
		cmd := line[semi+1:]
		day := ts.Format("2006-01-02")
		s, ok := days[day]
		if !ok {
			s = &session.Session{
				Source: z.Name(), ID: machine + "/" + day, Machine: machine,
				Dir: home, Title: "shell " + day, Start: ts,
			}
			days[day] = s
			order = append(order, day)
		}
		s.End = ts
		s.Messages = append(s.Messages, session.Message{Role: session.RoleUser, Time: ts, Text: strings.TrimSuffix(cmd, "\\")})
		if strings.HasSuffix(cmd, "\\") {
			cur = &s.Messages[len(s.Messages)-1]
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for _, day := range order {
		s := days[day]
		fp := fmt.Sprintf("%d-%d", len(s.Messages), s.End.Unix())
		key := s.Key()
		if known, err := sink.Known(ctx, key); err != nil {
			return err
		} else if known == fp {
			continue
		}
		if err := sink.Put(ctx, s, fp); err != nil {
			return err
		}
	}
	return nil
}
