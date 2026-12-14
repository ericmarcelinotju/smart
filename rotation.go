package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
)

// rotation decides which payload each run sends, keeping one day together:
//
//   - Payload files are grouped by their name before the last "-", so
//     wfh-01.form, wfh-02.form ... form group "wfh" and wfo-01.form ... form
//     group "wfo". A file without "-" is a group of its own.
//   - The first run of each new day moves to the next group (wfh, wfo, wfh,
//     ...). Every run that day uses that group, so clock-in and clock-out
//     send the same location.
//   - Within a group, each run takes the group's next file in turn, so the
//     photos still change.
//
// The position is saved to a JSON file so it continues across restarts.
type rotation struct {
	path   string
	groups []payloadGroup
	st     rotationState
}

type payloadGroup struct {
	name  string
	items []int // indices into cfg.payloads, in file-name order
}

type rotationState struct {
	Day   string         `json:"day"`   // date of the latest run, YYYY-MM-DD
	Group int            `json:"group"` // group used on Day
	Next  map[string]int `json:"next"`  // per group: index of its next file
}

// groupName returns the group a payload belongs to: "wfh-01" -> "wfh".
// Payloads from API_FORM or API_BODY have no file name, so each is its own
// group.
func groupName(p payload, i int) string {
	name := strings.TrimSuffix(p.source, ".form")
	if name == "" {
		return fmt.Sprintf("option %d", i+1)
	}
	if j := strings.LastIndex(name, "-"); j > 0 {
		return name[:j]
	}
	return name
}

func newRotation(path string, payloads []payload) *rotation {
	r := &rotation{path: path, st: rotationState{Next: map[string]int{}}}
	pos := map[string]int{}
	for i, p := range payloads {
		name := groupName(p, i)
		g, ok := pos[name]
		if !ok {
			g = len(r.groups)
			pos[name] = g
			r.groups = append(r.groups, payloadGroup{name: name})
		}
		r.groups[g].items = append(r.groups[g].items, i)
	}

	// A missing or unreadable state file (including the plain number older
	// versions wrote) just starts the rotation from the beginning.
	if b, err := os.ReadFile(path); err == nil {
		var st rotationState
		if json.Unmarshal(b, &st) == nil {
			if st.Next == nil {
				st.Next = map[string]int{}
			}
			if st.Group < 0 {
				st.Group = 0
			}
			st.Group %= len(r.groups)
			r.st = st
		}
	}
	return r
}

// pick returns the payload index for a run on day (YYYY-MM-DD). The first run
// on a new day moves on to the next group.
func (r *rotation) pick(day string) int {
	if r.st.Day != day {
		if r.st.Day != "" {
			r.st.Group = (r.st.Group + 1) % len(r.groups)
		}
		r.st.Day = day
	}
	g := r.groups[r.st.Group]
	return g.items[r.st.Next[g.name]%len(g.items)]
}

// group returns the name of the group the last pick came from.
func (r *rotation) group() string { return r.groups[r.st.Group].name }

// done records that the picked payload was sent, so the group's next file
// is used next time, and saves the position.
func (r *rotation) done() {
	g := r.groups[r.st.Group]
	r.st.Next[g.name] = (r.st.Next[g.name] + 1) % len(g.items)
	if len(r.groups) == 1 && len(g.items) == 1 {
		return // nothing to rotate, so no state file
	}
	b, _ := json.Marshal(r.st)
	if err := os.WriteFile(r.path, b, 0o644); err != nil {
		log.Printf("could not save rotation state: %v", err)
	}
}
