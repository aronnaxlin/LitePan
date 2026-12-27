package store

import (
	"testing"
)

func TestCLIState(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, Options{Memory: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	st := NewCLIState(db)

	if err := st.SaveJournal(ctx, CLIJournal{
		ID:         "20261227-100000-001",
		AccountID:  1,
		Title:      "mv test",
		PlanJSON:   `{"version":1}`,
		ReportJSON: `{"ok":true}`,
		CreatedAt:  "2026-12-27T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	gotJ, err := st.GetJournal(ctx, "20261227-100000-001")
	if err != nil || gotJ.Title != "mv test" {
		t.Fatalf("get journal: %+v %v", gotJ, err)
	}
	listJ, err := st.ListJournals(ctx, 1, 10)
	if err != nil || len(listJ) != 1 {
		t.Fatalf("list journals: %d %v", len(listJ), err)
	}

	if err := st.UpsertPublishJob(ctx, CLIPublishJob{
		ID:         "pub-1",
		AccountID:  1,
		Mode:       "targeted",
		Status:     "running",
		ResultJSON: `{"steps":[]}`,
		CreatedAt:  "2026-12-27T10:00:00Z",
		UpdatedAt:  "2026-12-27T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertPublishJob(ctx, CLIPublishJob{
		ID:         "pub-1",
		AccountID:  1,
		Mode:       "targeted",
		Status:     "done",
		ResultJSON: `{"failed":0}`,
		UpdatedAt:  "2026-12-27T10:00:05Z",
	}); err != nil {
		t.Fatal(err)
	}
	gotJob, err := st.GetPublishJob(ctx, "pub-1")
	if err != nil || gotJob.Status != "done" || gotJob.ResultJSON != `{"failed":0}` {
		t.Fatalf("get job: %+v %v", gotJob, err)
	}

	if err := st.SetKV(ctx, "binding:/Animate", "lib-1"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, "binding:/Movie", "lib-2"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := st.GetKV(ctx, "binding:/Animate"); err != nil || !ok || v != "lib-1" {
		t.Fatalf("get kv: %q %v %v", v, ok, err)
	}
	entries, err := st.ListKVPrefix(ctx, "binding:")
	if err != nil || len(entries) != 2 {
		t.Fatalf("list kv prefix: %d %v", len(entries), err)
	}
	if err := st.DeleteKV(ctx, "binding:/Movie"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.GetKV(ctx, "binding:/Movie"); err != nil || ok {
		t.Fatalf("delete kv failed: %v %v", ok, err)
	}
}
