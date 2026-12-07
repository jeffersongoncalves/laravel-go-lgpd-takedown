package lgpdtakedown_test

import (
	"context"
	"encoding/json"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/schema"

	"github.com/jeffersongoncalves/laravel-go-lgpd-takedown"
	"github.com/jeffersongoncalves/laravel-go-privacy"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newApp(t *testing.T) (*laraveltest.Client, context.Context, *lgpdtakedown.Package) {
	t.Helper()
	client := laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{lgpdtakedown.New(func(cfg *lgpdtakedown.Config) {
			cfg.Reportables = map[string]lgpdtakedown.Reportable{"post": {Table: "posts", HiddenAt: "taken_down_at", Author: "user_id"}}
		})},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:", "LGPD_TAKEDOWN_ROUTE": "lgpd/takedown"}),
		laraveltest.RefreshDatabase)
	ctx := client.Context()
	ok(t, schema.Create(ctx, "posts", func(t *schema.Blueprint) {
		t.ID()
		t.BigInteger("user_id")
		t.Timestamp("taken_down_at").Nullable()
	}))
	for _, user := range []int{7, 8} {
		ok(t, db.Table("posts").Insert(ctx, db.Values{"user_id": user}))
	}
	return client, ctx, lgpdtakedown.From(ctx)
}

func hidden(ctx context.Context, id int) bool {
	return must(db.Table("posts").Where("id", "=", id).WhereNotNull("taken_down_at").Exists(ctx))
}

func notice(id string, category lgpdtakedown.Category) lgpdtakedown.Notice {
	return lgpdtakedown.Notice{Content: privacy.Subject{Kind: "post", ID: id}, Name: "Ana", Email: " Ana@Example.com ",
		Role: lgpdtakedown.Representative, Category: category}
}

func TestNoticesRemovalAppealAndAuthorityReports(t *testing.T) {
	_, ctx, takedown := newApp(t)

	anonymous := notice("1", lgpdtakedown.Bullying)
	anonymous.Name = " "
	if _, err := takedown.Report(ctx, anonymous); err == nil {
		t.Error("reporter must be identified")
	}
	if _, err := takedown.Report(ctx, notice("99", lgpdtakedown.Bullying)); err == nil {
		t.Error("missing content")
	}

	grave := must(takedown.Report(ctx, notice("1", lgpdtakedown.Grooming)))
	if grave.Status != lgpdtakedown.Removed || !grave.Automated || grave.ReporterEmail != "ana@example.com" || !hidden(ctx, 1) {
		t.Errorf("grave content goes down at once: %+v", grave)
	}
	if author := must(takedown.Author(ctx, grave)); author != "7" {
		t.Errorf("author = %q", author)
	}
	if len(must(lgpdtakedown.OwingAuthorityReport(ctx))) != 1 {
		t.Error("owes the authority report")
	}
	ok(t, lgpdtakedown.ReportedToAuthority(ctx, &grave, "SaferNet-1"))
	if len(must(lgpdtakedown.OwingAuthorityReport(ctx))) != 0 {
		t.Error("reported")
	}

	ok(t, lgpdtakedown.FileAppeal(ctx, &grave, "It was a family photo"))
	if lgpdtakedown.FileAppeal(ctx, &grave, "again") == nil || len(must(lgpdtakedown.AwaitingAppealDecision(ctx))) != 1 {
		t.Error("one appeal")
	}
	ok(t, takedown.DecideAppeal(ctx, &grave, true, "Restored after review"))
	if hidden(ctx, 1) || grave.RestoredAt == nil {
		t.Error("restored")
	}

	bullying := must(takedown.Report(ctx, notice("2", lgpdtakedown.Bullying)))
	if bullying.Status != lgpdtakedown.Open || hidden(ctx, 2) {
		t.Error("open")
	}
	ok(t, lgpdtakedown.Reject(ctx, &bullying, "Not bullying", false))
	if takedown.Remove(ctx, &bullying, "x", false) == nil {
		t.Error("already decided")
	}
}

func TestFlagsAbusiveReporters(t *testing.T) {
	_, ctx, takedown := newApp(t)
	for range 5 {
		r := must(takedown.Report(ctx, notice("2", lgpdtakedown.Other)))
		ok(t, lgpdtakedown.Reject(ctx, &r, "Unfounded", false))
	}
	if !must(takedown.IsAbusiveReporter(ctx, "ana@example.com")) || !must(takedown.Report(ctx, notice("2", lgpdtakedown.Other))).ReporterFlagged {
		t.Error("flagged")
	}
}

func TestPublicNoticeEndpoint(t *testing.T) {
	client, ctx, _ := newApp(t)
	created := client.PostJSON("/lgpd/takedown", map[string]any{"type": "post", "id": 2, "name": "Ana",
		"email": "ana@example.com", "role": "victim", "category": "self_harm"}).AssertStatus(201)
	var body map[string]any
	ok(t, json.Unmarshal([]byte(created.Body), &body))
	if body["status"] != "open" {
		t.Errorf("body = %v", body)
	}
	client.PostJSON("/lgpd/takedown", map[string]any{"type": "comment", "id": 1, "name": "Ana",
		"email": "ana@example.com", "role": "victim", "category": "other"}).AssertStatus(404)
	client.PostJSON("/lgpd/takedown", map[string]any{"type": "post", "id": 1, "name": "Ana",
		"email": "ana@example.com", "role": "nobody", "category": "other"}).AssertStatus(422)
	if n := must(model.Query[lgpdtakedown.Report]().Count(ctx)); n != 1 {
		t.Errorf("reports = %d", n)
	}
	client.Command("lgpd:takedown").AssertSuccessful().AssertOutputContains("open: 1")
}
