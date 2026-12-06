package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/mirza-src/chronicle/internal/session"
)

// Inbox reads chats exported from cloud assistants and dropped into a
// directory. A .json file in the common session format is taken as is;
// any other text file (.md, .txt) becomes a session whose single user
// message is the file's content.
type Inbox struct{ Dir string }

func (Inbox) Name() string { return "inbox" }

func (in Inbox) Scan(ctx context.Context, _, machine string, sink Sink) error {
	entries, err := os.ReadDir(in.Dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(in.Dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(b)
		fp := hex.EncodeToString(sum[:8])
		info, _ := e.Info()
		id := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		key := in.Name() + "/" + id
		if known, err := sink.Known(ctx, key); err != nil {
			return err
		} else if known == fp {
			continue
		}
		var s session.Session
		if filepath.Ext(e.Name()) != ".json" || json.Unmarshal(b, &s) != nil || len(s.Messages) == 0 {
			s = session.Session{
				Title:    id,
				Start:    info.ModTime(),
				End:      info.ModTime(),
				Messages: []session.Message{{Role: session.RoleUser, Text: string(b)}},
			}
		}
		s.Source, s.ID, s.Machine, s.Dir = in.Name(), id, machine, ""
		if s.End.IsZero() {
			s.End = info.ModTime()
			s.Start = s.End
		}
		if err := sink.Put(ctx, &s, fp); err != nil {
			return err
		}
	}
	return nil
}
