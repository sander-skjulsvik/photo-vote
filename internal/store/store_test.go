package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

var ctx = context.Background()

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path, Limits{MaxItemsPerPoll: 3, MaxStorageBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func pollWithItems(t *testing.T, s *Store, state State, n int) (Poll, []Item) {
	t.Helper()
	p, err := s.CreatePoll(ctx, "A poll")
	if err != nil {
		t.Fatal(err)
	}
	items := make([]Item, n)
	for i := range items {
		items[i], err = s.AddPhoto(ctx, p.ID, Photo{JPEG: []byte("image"), Width: 10, Height: 20})
		if err != nil {
			t.Fatal(err)
		}
	}
	if state != StateDraft {
		if err := s.SetState(ctx, p.ID, StateDraft, StateOpen); err != nil {
			t.Fatal(err)
		}
	}
	if state == StateClosed {
		if err := s.SetState(ctx, p.ID, StateOpen, StateClosed); err != nil {
			t.Fatal(err)
		}
	}
	p.State = state
	return p, items
}

func TestRatingsReplaceAndClear(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateOpen, 2)
	voter := []byte("voter")
	a, b := items[0].ID, items[1].ID

	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: voter}, map[string]int{a: 3, b: 5}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: voter}, map[string]int{a: 1}); err != nil {
		t.Fatal(err)
	}
	got, err := s.VoterRatings(ctx, p.ID, voter)
	if err != nil {
		t.Fatal(err)
	}
	if got[a] != 1 || got[b] != 5 {
		t.Errorf("ratings = %v, want the first replaced and the second untouched", got)
	}
	totals, voters, err := s.Totals(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if totals[a].Count != 1 || voters != 1 {
		t.Errorf("changing a rating added a vote: totals %v, voters %d", totals, voters)
	}

	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: voter}, map[string]int{a: 0}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.VoterRatings(ctx, p.ID, voter)
	if _, ok := got[a]; ok {
		t.Errorf("score 0 didn't clear the rating: %v", got)
	}
}

func TestTotalsAcrossVoters(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateOpen, 2)
	a, b := items[0].ID, items[1].ID
	for voter, score := range map[string]int{"one": 2, "two": 5} {
		if err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte(voter)}, map[string]int{a: score}); err != nil {
			t.Fatal(err)
		}
	}
	totals, voters, err := s.Totals(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if voters != 2 || totals[a].Count != 2 || totals[a].Average != 3.5 {
		t.Errorf("voters %d, total %+v; want 2 voters, count 2, average 3.5", voters, totals[a])
	}
	if _, ok := totals[b]; ok {
		t.Errorf("an unrated item has a total: %+v", totals[b])
	}
}

func TestRatingsOnlyWhileOpen(t *testing.T) {
	s, _ := open(t)
	for _, state := range []State{StateDraft, StateClosed} {
		p, items := pollWithItems(t, s, state, 1)
		err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte("voter")}, map[string]int{items[0].ID: 3})
		if !errors.Is(err, ErrConflict) {
			t.Errorf("%s poll: err = %v, want ErrConflict", state, err)
		}
	}
}

func TestRatingsRejectInvalid(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateOpen, 1)
	other, otherItems := pollWithItems(t, s, StateOpen, 1)

	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte("v")}, map[string]int{otherItems[0].ID: 3}); !errors.Is(err, ErrNotFound) {
		t.Errorf("item from another poll: err = %v, want ErrNotFound", err)
	}
	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte("v")}, map[string]int{items[0].ID: 6}); err == nil {
		t.Error("score 6 was accepted")
	}
	totals, _, _ := s.Totals(ctx, other.ID)
	if len(totals) != 0 {
		t.Errorf("rejected rating was stored: %v", totals)
	}
}

func TestPhotosOnlyChangeInDraft(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateOpen, 1)
	if _, err := s.AddPhoto(ctx, p.ID, Photo{JPEG: []byte("x")}); !errors.Is(err, ErrConflict) {
		t.Errorf("adding to an open poll: err = %v, want ErrConflict", err)
	}
	if err := s.DeleteItem(ctx, p.ID, items[0].ID); !errors.Is(err, ErrConflict) {
		t.Errorf("deleting from an open poll: err = %v, want ErrConflict", err)
	}
}

// Notes are fixed once voting starts, so every rating is given against the
// same text.
func TestDescriptionLockedOnceOpen(t *testing.T) {
	s, _ := open(t)
	draft, draftItems := pollWithItems(t, s, StateDraft, 1)
	if _, err := s.SetDescription(ctx, draftItems[0].ID, "fixed a typo"); err != nil {
		t.Errorf("draft: %v", err)
	}
	got, _ := s.Items(ctx, draft.ID)
	if got[0].Description != "fixed a typo" {
		t.Errorf("description = %q", got[0].Description)
	}
	for _, state := range []State{StateOpen, StateClosed} {
		_, items := pollWithItems(t, s, state, 1)
		if _, err := s.SetDescription(ctx, items[0].ID, "new"); !errors.Is(err, ErrConflict) {
			t.Errorf("%s poll: err = %v, want ErrConflict", state, err)
		}
	}
}

func TestSetDescriptionsIsAllOrNothing(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateDraft, 2)
	if err := s.SetDescriptions(ctx, p.ID, map[string]string{items[0].ID: "first", items[1].ID: "second"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Items(ctx, p.ID)
	if got[0].Description != "first" || got[1].Description != "second" {
		t.Errorf("descriptions = %q, %q", got[0].Description, got[1].Description)
	}

	err := s.SetDescriptions(ctx, p.ID, map[string]string{items[0].ID: "changed", "no-such-item": "new"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("with an unknown item: err = %v, want ErrNotFound", err)
	}
	got, _ = s.Items(ctx, p.ID)
	if got[0].Description != "first" {
		t.Errorf("a failed save still changed a description to %q", got[0].Description)
	}
}

func TestSetDescriptionsLockedOnceOpen(t *testing.T) {
	s, _ := open(t)
	for _, state := range []State{StateOpen, StateClosed} {
		p, items := pollWithItems(t, s, state, 1)
		if err := s.SetDescriptions(ctx, p.ID, map[string]string{items[0].ID: "new"}); !errors.Is(err, ErrConflict) {
			t.Errorf("%s poll: err = %v, want ErrConflict", state, err)
		}
	}
}

// An item can only be changed through its own poll, even by the owner.
func TestItemsOnlyChangeThroughTheirOwnPoll(t *testing.T) {
	s, _ := open(t)
	a, aItems := pollWithItems(t, s, StateDraft, 1)
	b, bItems := pollWithItems(t, s, StateDraft, 1)

	err := s.SetDescriptions(ctx, a.ID, map[string]string{aItems[0].ID: "a", bItems[0].ID: "b"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("note for another poll's item: err = %v, want ErrNotFound", err)
	}
	for _, p := range []Poll{a, b} {
		if got, _ := s.Items(ctx, p.ID); got[0].Description != "" {
			t.Errorf("a refused save changed a note in %s to %q", p.ID, got[0].Description)
		}
	}

	if err := s.DeleteItem(ctx, a.ID, bItems[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting another poll's item: err = %v, want ErrNotFound", err)
	}
	if got, _ := s.Items(ctx, b.ID); len(got) != 1 {
		t.Errorf("the other poll has %d items, want 1", len(got))
	}
}

func TestLimits(t *testing.T) {
	s, _ := open(t)
	p, _ := pollWithItems(t, s, StateDraft, 3)
	if _, err := s.AddPhoto(ctx, p.ID, Photo{JPEG: []byte("x")}); !errors.Is(err, ErrLimit) {
		t.Errorf("fourth photo: err = %v, want ErrLimit", err)
	}
	q, _ := pollWithItems(t, s, StateDraft, 0)
	big := make([]byte, 1<<20)
	if _, err := s.AddPhoto(ctx, q.ID, Photo{JPEG: big}); !errors.Is(err, ErrLimit) {
		t.Errorf("over the storage limit: err = %v, want ErrLimit", err)
	}
}

func TestSetStateRejectsWrongTransition(t *testing.T) {
	s, _ := open(t)
	p, _ := pollWithItems(t, s, StateDraft, 0)
	if err := s.SetState(ctx, p.ID, StateOpen, StateClosed); !errors.Is(err, ErrConflict) {
		t.Errorf("err = %v, want ErrConflict", err)
	}
	if err := s.SetState(ctx, "missing", StateDraft, StateOpen); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestDeletePollErasesDataFromDisk(t *testing.T) {
	s, path := open(t)
	marker := []byte("UNIQUE-PHOTO-BYTES-THAT-MUST-NOT-SURVIVE")
	p, _ := pollWithItems(t, s, StateDraft, 0)
	photo := append(bytes.Repeat([]byte{0xAB}, 8000), marker...) // spans overflow pages
	item, err := s.AddPhoto(ctx, p.ID, Photo{JPEG: photo})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, p.ID, StateDraft, StateOpen); err != nil {
		t.Fatal(err)
	}
	voter := []byte("VOTER-HASH-MARKER")
	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: voter}, map[string]int{item.ID: 4}); err != nil {
		t.Fatal(err)
	}
	if !fileContains(t, path, marker) {
		t.Fatal("test is broken: the marker was never on disk")
	}

	if err := s.DeletePoll(ctx, p.ID); err != nil {
		t.Fatal(err)
	}

	for _, needle := range [][]byte{marker, voter, []byte(p.ID)} {
		if fileContains(t, path, needle) {
			t.Errorf("%q is still on disk after deleting the poll", needle)
		}
	}
	if _, err := s.Photo(ctx, item.PhotoID); !errors.Is(err, ErrNotFound) {
		t.Errorf("photo still readable: %v", err)
	}
	if err := s.DeletePoll(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: err = %v, want ErrNotFound", err)
	}
}

// fileContains looks through the database and its write-ahead log.
func fileContains(t *testing.T, path string, needle []byte) bool {
	t.Helper()
	// Flush the WAL contents into view by reading both files as they are.
	for _, p := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, needle) {
			return true
		}
	}
	return false
}

func TestReopenKeepsSchemaAndData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	limits := Limits{MaxItemsPerPoll: 3, MaxStorageBytes: 1 << 20}
	s, err := Open(path, limits)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.CreatePoll(ctx, "Keep me")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(path, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Poll(ctx, p.ID)
	if err != nil || got.Title != "Keep me" {
		t.Errorf("poll after reopen = %+v, err %v", got, err)
	}
}

// The live database was made by the first schema and already holds a poll, so
// every migration has to keep existing rows and give them sensible defaults.
func TestMigrationKeepsExistingPolls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		migrations[0],
		`PRAGMA user_version = 1`,
		`INSERT INTO polls (id, title, state, created_at) VALUES ('p1', 'Old poll', 'open', 1)`,
		`INSERT INTO items (id, poll_id, position, description) VALUES ('i1', 'p1', 1, 'old note')`,
		`INSERT INTO photos (id, item_id, width, height, jpeg) VALUES ('ph1', 'i1', 10, 20, x'00')`,
		`INSERT INTO ratings (voter_hash, item_id, score) VALUES (x'01', 'i1', 4)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	s, err := Open(path, Limits{MaxItemsPerPoll: 3, MaxStorageBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(migrations) {
		t.Errorf("schema version = %d (err %v), want %d", version, err, len(migrations))
	}
	p, err := s.Poll(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Old poll" || p.State != StateOpen || p.Description != "" || !p.Anonymous {
		t.Errorf("migrated poll = %+v, want the old title and state, anonymous, with no description", p)
	}
	items, _ := s.Items(ctx, "p1")
	if len(items) != 1 || items[0].Description != "old note" {
		t.Errorf("migrated items = %+v", items)
	}
	totals, _, _ := s.Totals(ctx, "p1")
	if totals["i1"].Count != 1 || totals["i1"].Average != 4 {
		t.Errorf("migrated totals = %+v", totals)
	}
}

// The poll description follows the same rule as the notes: fixed once open.
func TestPollDescriptionLockedOnceOpen(t *testing.T) {
	s, _ := open(t)
	draft, _ := pollWithItems(t, s, StateDraft, 0)
	if err := s.SaveDraft(ctx, draft.ID, &Settings{Description: "What to rate"}, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Poll(ctx, draft.ID); got.Description != "What to rate" {
		t.Errorf("description = %q", got.Description)
	}
	for _, state := range []State{StateOpen, StateClosed} {
		p, _ := pollWithItems(t, s, state, 0)
		if err := s.SaveDraft(ctx, p.ID, &Settings{Description: "new"}, nil); !errors.Is(err, ErrConflict) {
			t.Errorf("%s poll: err = %v, want ErrConflict", state, err)
		}
		if got, _ := s.Poll(ctx, p.ID); got.Description != "" {
			t.Errorf("%s poll's description changed to %q", state, got.Description)
		}
	}
	if err := s.SaveDraft(ctx, "no-such-poll", &Settings{}, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown poll: err = %v, want ErrNotFound", err)
	}
}

func TestSaveDraftIsAllOrNothing(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateDraft, 1)
	err := s.SaveDraft(ctx, p.ID, &Settings{Description: "changed"}, map[string]string{items[0].ID: "note", "no-such-item": "x"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
	if got, _ := s.Poll(ctx, p.ID); got.Description != "" {
		t.Errorf("a failed save still changed the description to %q", got.Description)
	}
}

func TestNewPollsAreAnonymous(t *testing.T) {
	s, _ := open(t)
	p, _ := pollWithItems(t, s, StateDraft, 0)
	if got, _ := s.Poll(ctx, p.ID); !got.Anonymous || !p.Anonymous {
		t.Errorf("a new poll isn't anonymous: %+v", got)
	}
}

// In an anonymous poll the voter's name never reaches the database, even
// though the caller passes it.
func TestAnonymousPollNeverStoresNames(t *testing.T) {
	s, path := open(t)
	p, items := pollWithItems(t, s, StateOpen, 1)
	const name = "A-PRIVATE-NAME"
	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte("voter"), Name: name}, map[string]int{items[0].ID: 4}); err != nil {
		t.Fatal(err)
	}
	named, err := s.NamedRatings(ctx, p.ID)
	if err != nil || len(named) != 0 {
		t.Errorf("named ratings = %v, err %v, want none", named, err)
	}
	var rows int
	s.db.QueryRow(`SELECT COUNT(*) FROM voters`).Scan(&rows)
	if rows != 0 {
		t.Errorf("voters has %d rows", rows)
	}
	if fileContains(t, path, []byte(name)) || fileContains(t, path+"-wal", []byte(name)) {
		t.Error("the name is written to disk")
	}
}

func TestNamedPollShowsWhoGaveWhat(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateDraft, 2)
	if err := s.SaveDraft(ctx, p.ID, &Settings{Anonymous: false}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, p.ID, StateDraft, StateOpen); err != nil {
		t.Fatal(err)
	}
	a, b := items[0].ID, items[1].ID
	save := func(hash, name string, scores map[string]int) {
		t.Helper()
		if err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte(hash), Name: name}, scores); err != nil {
			t.Fatal(err)
		}
	}
	save("h1", "Bea", map[string]int{a: 5, b: 2})
	save("h2", "Al", map[string]int{a: 3})
	save("h1", "Bea renamed", map[string]int{b: 0}) // a later save updates the name and clears b

	named, err := s.NamedRatings(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []NamedRating{{"Al", 3}, {"Bea renamed", 5}}
	if len(named[a]) != 2 || named[a][0] != want[0] || named[a][1] != want[1] {
		t.Errorf("photo a = %v, want %v", named[a], want)
	}
	if len(named[b]) != 0 {
		t.Errorf("photo b = %v, want the cleared rating gone", named[b])
	}
	// Ratings are still stored under the hash, as in anonymous polls.
	if got, _ := s.VoterRatings(ctx, p.ID, []byte("h1")); got[a] != 5 {
		t.Errorf("voter ratings = %v", got)
	}
}

func TestAnonymousSettingLockedOnceOpen(t *testing.T) {
	s, _ := open(t)
	for _, state := range []State{StateOpen, StateClosed} {
		p, _ := pollWithItems(t, s, state, 0)
		if err := s.SaveDraft(ctx, p.ID, &Settings{Anonymous: false}, nil); !errors.Is(err, ErrConflict) {
			t.Errorf("%s poll: err = %v, want ErrConflict", state, err)
		}
		if got, _ := s.Poll(ctx, p.ID); !got.Anonymous {
			t.Errorf("%s poll became named", state)
		}
	}
}

func TestDeletePollRemovesNames(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateDraft, 1)
	s.SaveDraft(ctx, p.ID, &Settings{Anonymous: false}, nil)
	s.SetState(ctx, p.ID, StateDraft, StateOpen)
	if err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte("h"), Name: "N"}, map[string]int{items[0].ID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePoll(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	var rows int
	s.db.QueryRow(`SELECT COUNT(*) FROM voters`).Scan(&rows)
	if rows != 0 {
		t.Errorf("deleting the poll left %d names", rows)
	}
}

func TestCommentsSaveReplaceAndClear(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateOpen, 2)
	v := Voter{Hash: []byte("voter")}
	a, b := items[0].ID, items[1].ID
	if err := s.SaveVotes(ctx, p.ID, v, nil, map[string]string{a: "first", b: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveVotes(ctx, p.ID, v, map[string]int{a: 4}, map[string]string{a: "changed", b: ""}); err != nil {
		t.Fatal(err)
	}
	got, err := s.VoterComments(ctx, p.ID, v.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[a] != "changed" {
		t.Errorf("comments = %v, want the first changed and the second cleared", got)
	}
	if other, _ := s.VoterComments(ctx, p.ID, []byte("someone else")); len(other) != 0 {
		t.Errorf("another voter sees %v", other)
	}
	if r, _ := s.VoterRatings(ctx, p.ID, v.Hash); r[a] != 4 {
		t.Errorf("the rating saved with the comment = %v", r)
	}
}

func TestCommentsOnlyWhileOpenAndOnlyInTheirPoll(t *testing.T) {
	s, _ := open(t)
	for _, state := range []State{StateDraft, StateClosed} {
		p, items := pollWithItems(t, s, state, 1)
		err := s.SaveVotes(ctx, p.ID, Voter{Hash: []byte("v")}, nil, map[string]string{items[0].ID: "x"})
		if !errors.Is(err, ErrConflict) {
			t.Errorf("%s poll: err = %v, want ErrConflict", state, err)
		}
	}
	p, _ := pollWithItems(t, s, StateOpen, 1)
	_, other := pollWithItems(t, s, StateOpen, 1)
	err := s.SaveVotes(ctx, p.ID, Voter{Hash: []byte("v")}, nil, map[string]string{other[0].ID: "x"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("another poll's item: err = %v, want ErrNotFound", err)
	}
}

// The owner's list of comments must not tie one person's comments together in
// an anonymous poll, so it's sorted by text, not stored order.
func TestAnonymousCommentsHaveNoNameAndAreSortedByText(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateOpen, 2)
	a, b := items[0].ID, items[1].ID
	save := func(hash, name string, comments map[string]string) {
		t.Helper()
		if err := s.SaveVotes(ctx, p.ID, Voter{Hash: []byte(hash), Name: name}, nil, comments); err != nil {
			t.Fatal(err)
		}
	}
	// Hash order is h1, h2, so stored order would put h1 first under both.
	save("h1", "One", map[string]string{a: "zebra", b: "apple"})
	save("h2", "Two", map[string]string{a: "mango", b: "pear"})

	got, err := s.Comments(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]Comment{a: {{"", "mango"}, {"", "zebra"}}, b: {{"", "apple"}, {"", "pear"}}}
	for id, w := range want {
		if !slices.Equal(got[id], w) {
			t.Errorf("comments on %s = %v, want %v", id, got[id], w)
		}
	}
}

func TestNamedCommentsShowTheWriter(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateDraft, 1)
	s.SaveDraft(ctx, p.ID, &Settings{Anonymous: false}, nil)
	s.SetState(ctx, p.ID, StateDraft, StateOpen)
	if err := s.SaveVotes(ctx, p.ID, Voter{Hash: []byte("h2"), Name: "Bea"}, nil, map[string]string{items[0].ID: "nice"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveVotes(ctx, p.ID, Voter{Hash: []byte("h1"), Name: "Al"}, nil, map[string]string{items[0].ID: "too dark"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Comments(ctx, p.ID)
	want := []Comment{{"Al", "too dark"}, {"Bea", "nice"}}
	if !slices.Equal(got[items[0].ID], want) {
		t.Errorf("comments = %v, want %v", got[items[0].ID], want)
	}
}

func TestDeletePollRemovesComments(t *testing.T) {
	s, path := open(t)
	p, items := pollWithItems(t, s, StateOpen, 1)
	const body = "A-PRIVATE-COMMENT"
	if err := s.SaveVotes(ctx, p.ID, Voter{Hash: []byte("h")}, nil, map[string]string{items[0].ID: body}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePoll(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	var rows int
	s.db.QueryRow(`SELECT COUNT(*) FROM comments`).Scan(&rows)
	if rows != 0 {
		t.Errorf("deleting the poll left %d comments", rows)
	}
	if fileContains(t, path, []byte(body)) {
		t.Error("the deleted comment is still on disk")
	}
}

func TestTotalsStandardDeviation(t *testing.T) {
	s, _ := open(t)
	p, items := pollWithItems(t, s, StateOpen, 3)
	cases := [][]int{{1, 5}, {3, 3, 3}, {1, 2, 3, 4, 5}}
	want := []float64{2, 0, math.Sqrt2} // population, not sample
	for n, scores := range cases {
		for v, score := range scores {
			if err := s.SaveRatings(ctx, p.ID, Voter{Hash: []byte{byte(v)}}, map[string]int{items[n].ID: score}); err != nil {
				t.Fatal(err)
			}
		}
	}
	totals, _, err := s.Totals(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for n, it := range items {
		if got := totals[it.ID].StdDev; math.Abs(got-want[n]) > 1e-9 {
			t.Errorf("scores %v: standard deviation = %v, want %v", cases[n], got, want[n])
		}
	}
}
