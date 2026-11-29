package audit

import (
	"errors"
	"testing"
	"time"
)

func fixedRecord() Record {
	return Record{
		Entry: Entry{
			Tenant:  "tenant-a",
			Actor:   "user-1",
			Action:  "version.created",
			Refs:    map[string]string{"version": "v", "agent": "fixture-agent"},
			Digests: map[string]string{"threat_model": "sha256:" + sixtyFour("ab")},
		},
		Seq:          2,
		ChainVersion: 1,
		OccurredAt:   time.Date(2026, 11, 29, 12, 0, 0, 123456000, time.UTC),
		PrevHash:     genesisHash,
	}
}

func sixtyFour(pair string) string {
	out := ""
	for range 32 {
		out += pair
	}
	return out
}

// The expected values were produced outside this package, with printf and
// shasum, so a change to the format of chain version 1 fails here.
func TestPreimageOfChainVersionOneIsFixed(t *testing.T) {
	const wantPreimage = "1:1,1:2,16:1795953600123456,8:tenant-a,6:user-1,15:version.created," +
		"1:2,5:agent,13:fixture-agent,7:version,1:v," +
		"1:1,12:threat_model,71:sha256:abababababababababababababababababababababababababababababababab," +
		"71:sha256:0000000000000000000000000000000000000000000000000000000000000000,"
	const wantHash = "sha256:49b50d9a854140d51a7c668ea9012630a0e0be7db4a08bc8e1ebb06ac6dd5dfd"

	rec := fixedRecord()
	if got := string(preimage(rec)); got != wantPreimage {
		t.Fatalf("preimage =\n%s\nwant\n%s", got, wantPreimage)
	}
	if got := hashOf(rec); got != wantHash {
		t.Errorf("hash = %s, want %s", got, wantHash)
	}
}

func TestEntryWithInvalidUTF8IsRefused(t *testing.T) {
	const invalid = "fixture\xffagent"
	changes := map[string]func(*Entry){
		"tenant":         func(e *Entry) { e.Tenant = invalid },
		"actor":          func(e *Entry) { e.Actor = invalid },
		"action":         func(e *Entry) { e.Action = invalid },
		"reference":      func(e *Entry) { e.Refs["agent"] = invalid },
		"reference name": func(e *Entry) { e.Refs[invalid] = "fixture-agent" },
		"digest name":    func(e *Entry) { e.Digests[invalid] = "sha256:" + sixtyFour("ab") },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			entry := fixedRecord().Entry
			change(&entry)
			if err := entry.validate(); !errors.Is(err, ErrInvalidEntry) {
				t.Errorf("validate returned %v, want ErrInvalidEntry", err)
			}
		})
	}
	if err := fixedRecord().Entry.validate(); err != nil {
		t.Errorf("validate refused the unchanged entry: %v", err)
	}
}

func TestHashCoversEveryField(t *testing.T) {
	base := hashOf(fixedRecord())
	changes := map[string]func(*Record){
		"seq":           func(r *Record) { r.Seq++ },
		"chain version": func(r *Record) { r.ChainVersion++ },
		"time":          func(r *Record) { r.OccurredAt = r.OccurredAt.Add(time.Microsecond) },
		"tenant":        func(r *Record) { r.Tenant = "tenant-b" },
		"actor":         func(r *Record) { r.Actor = "user-2" },
		"action":        func(r *Record) { r.Action = "version.suspended" },
		"reference":     func(r *Record) { r.Refs["agent"] = "other-agent" },
		"digest":        func(r *Record) { r.Digests["threat_model"] = "sha256:" + sixtyFour("cd") },
		"previous hash": func(r *Record) { r.PrevHash = "sha256:" + sixtyFour("ef") },
		// Without length prefixes these two would hash the same bytes.
		"field boundary": func(r *Record) { r.Tenant, r.Actor = "tenant-au", "ser-1" },
		"moved pair": func(r *Record) {
			delete(r.Refs, "version")
			r.Digests["version"] = "v"
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			rec := fixedRecord()
			change(&rec)
			if hashOf(rec) == base {
				t.Errorf("changing the %s left the hash unchanged", name)
			}
		})
	}
}
