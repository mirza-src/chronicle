package collector

import (
	"context"
	"database/sql"
	"os"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/mirza-src/chronicle/internal/session"
	"github.com/mirza-src/chronicle/internal/store"
)

// linkGraph maps each chronicle session key ("source/id") to all linked
// copies synchronized by agentsync across providers (claude-code, agy, opencode).
type linkGraph struct {
	groups map[string][]string
}

func (g *linkGraph) Siblings(key string) []string {
	if g == nil || len(g.groups) == 0 {
		return nil
	}
	return g.groups[key]
}

// GroupKey returns a canonical identifier for the linked equivalence class of
// key (the lexicographically smallest key in its component, or key itself).
func (g *linkGraph) GroupKey(key string) string {
	sibs := g.Siblings(key)
	if len(sibs) == 0 {
		return key
	}
	return sibs[0]
}

// loadAgentSyncLinks reads agentsync's session_links table read-only and
// builds connected components of equivalent sessions across providers.
// Missing or unreadable databases yield an empty graph without error.
func loadAgentSyncLinks(ctx context.Context, dbPath string) *linkGraph {
	if strings.TrimSpace(dbPath) == "" {
		return &linkGraph{}
	}
	if _, err := os.Stat(dbPath); err != nil {
		return &linkGraph{}
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return &linkGraph{}
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `SELECT left_provider, left_id, right_provider, right_id FROM session_links`)
	if err != nil {
		return &linkGraph{}
	}
	defer rows.Close()

	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		p, ok := parent[x]
		if !ok || p == x {
			parent[x] = x
			return x
		}
		parent[x] = find(p)
		return parent[x]
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}

	for rows.Next() {
		var lp, lid, rp, rid string
		if rows.Scan(&lp, &lid, &rp, &rid) != nil {
			continue
		}
		lk := agentSyncChronicleKey(lp, lid)
		rk := agentSyncChronicleKey(rp, rid)
		if lk != "" && rk != "" {
			union(lk, rk)
		}
	}

	byRoot := map[string][]string{}
	for k := range parent {
		r := find(k)
		byRoot[r] = append(byRoot[r], k)
	}
	groups := make(map[string][]string, len(parent))
	for _, members := range byRoot {
		sort.Strings(members)
		for _, m := range members {
			groups[m] = members
		}
	}
	return &linkGraph{groups: groups}
}

func agentSyncChronicleKey(provider, id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude", "claude-code":
		return "claude-code/" + id
	case "agy", "antigravity":
		return "agy/" + id
	case "opencode":
		return "opencode/" + id
	default:
		return ""
	}
}

func sourcePriority(src string) int {
	switch src {
	case "agy":
		return 3
	case "claude-code":
		return 2
	case "opencode":
		return 1
	default:
		return 0
	}
}

func userMessageCount(s *session.Session) int {
	if s == nil {
		return 0
	}
	n := 0
	for _, m := range s.Messages {
		if m.Role == session.RoleUser && strings.TrimSpace(m.Text) != "" {
			n++
		}
	}
	return n
}

// sliceAfterUserMessages returns the tail of msgs starting at the (n+1)-th
// non-empty user message (0-indexed user message n). Returns nil if msgs has
// n or fewer user messages.
func sliceAfterUserMessages(msgs []session.Message, n int) []session.Message {
	if n <= 0 {
		return msgs
	}
	seen := 0
	for i, m := range msgs {
		if m.Role == session.RoleUser && strings.TrimSpace(m.Text) != "" {
			if seen == n {
				return msgs[i:]
			}
			seen++
		}
	}
	return nil
}

type siblingInfo struct {
	key            string
	source         string
	state          string
	users          int
	totalMsgs      int
	processedUsers int
}

// dedupDecision determines whether a session should be skipped as a duplicate
// of a linked copy from another provider, or whether only turns added after a
// linked sibling's processed prefix need to be processed.
func (c *Collector) dedupDecision(ctx context.Context, links *linkGraph, r store.SessionRow, s *session.Session) (skip bool, priorUsers int) {
	sibs := links.Siblings(r.Key)
	if len(sibs) <= 1 {
		return false, 0
	}

	myUsers := userMessageCount(s)
	myMsgs := len(s.Messages)
	myProc := c.processedUsers(ctx, r.Key, r.State, myUsers)
	maxProc := myProc

	var others []siblingInfo
	for _, k := range sibs {
		if k == r.Key {
			continue
		}
		var src, state string
		err := c.Store.DB().QueryRowContext(ctx, `SELECT source, state FROM sessions WHERE key=?`, k).Scan(&src, &state)
		if err != nil {
			continue // sibling not archived in chronicle
		}
		otherSess, err := c.Store.Session(ctx, k)
		if err != nil || otherSess.ParentID != "" || otherSess.Empty() {
			continue
		}
		u := userMessageCount(otherSess)
		p := c.processedUsers(ctx, k, state, u)
		if p > maxProc {
			maxProc = p
		}
		others = append(others, siblingInfo{
			key:            k,
			source:         src,
			state:          state,
			users:          u,
			totalMsgs:      len(otherSess.Messages),
			processedUsers: p,
		})
	}
	if len(others) == 0 {
		return false, 0
	}

	for _, o := range others {
		// Another linked copy has strictly more user turns (e.g. continued in
		// another agent without reverse sync): defer to that copy.
		if o.users > myUsers {
			return true, 0
		}
		if o.users < myUsers {
			continue
		}
		// Equal user turn count:
		// If the other sibling has already been processed up to this turn count,
		// this copy adds nothing new.
		if o.processedUsers >= myUsers && myProc < myUsers {
			return true, 0
		}
		if myProc >= myUsers && o.processedUsers < myUsers {
			continue
		}
		// Neither (or both) processed at this turn count: pick one deterministic
		// canonical copy. More total messages wins (native sessions preserve full
		// tool calls vs synthesized copies), then provider priority, then key.
		if o.totalMsgs != myMsgs {
			if o.totalMsgs > myMsgs {
				return true, 0
			}
			continue
		}
		if sp, mp := sourcePriority(o.source), sourcePriority(r.Source); sp != mp {
			if sp > mp {
				return true, 0
			}
			continue
		}
		if o.key < r.Key {
			return true, 0
		}
	}

	// This copy is canonical. If it hasn't been processed itself yet, skip any
	// prefix of user turns already covered by a linked sibling.
	if myProc == 0 && maxProc > 0 {
		if myUsers <= maxProc {
			return true, 0
		}
		return false, maxProc
	}
	return false, 0
}

func (c *Collector) processedUsers(ctx context.Context, key, state string, currentUsers int) int {
	if v, _ := c.Store.Get(ctx, "processed-users:"+key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	if state == "processed" {
		return currentUsers
	}
	return 0
}

// dedupSessionKeys collapses linked copies of the same conversation when
// gathering session digests for an effort, keeping the copy with the most user
// turns (breaking ties by total messages and source priority).
func (c *Collector) dedupSessionKeys(ctx context.Context, links *linkGraph, keys []string) []string {
	if links == nil || len(keys) <= 1 {
		return keys
	}
	type pick struct {
		key      string
		users    int
		msgs     int
		priority int
	}
	best := map[string]pick{}
	var order []string
	for _, k := range keys {
		gk := links.GroupKey(k)
		s, err := c.Store.Session(ctx, k)
		if err != nil {
			continue
		}
		cand := pick{
			key:      k,
			users:    userMessageCount(s),
			msgs:     len(s.Messages),
			priority: sourcePriority(s.Source),
		}
		prev, ok := best[gk]
		if !ok {
			best[gk] = cand
			order = append(order, gk)
			continue
		}
		if cand.users > prev.users ||
			(cand.users == prev.users && cand.msgs > prev.msgs) ||
			(cand.users == prev.users && cand.msgs == prev.msgs && cand.priority > prev.priority) {
			best[gk] = cand
		}
	}
	out := make([]string, 0, len(order))
	for _, gk := range order {
		out = append(out, best[gk].key)
	}
	return out
}
