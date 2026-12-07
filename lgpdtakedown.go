// Package lgpdtakedown is notice and takedown for children and adolescents (ECA Digital, Lei
// 15.211/2025, arts. 27 to 30) for Laravel for Go: notices must identify the reporter; apparent
// exploitation, sexual abuse, kidnapping or grooming is taken down at once and owes a report to
// the authorities; removed content is hidden but kept as evidence for a retention period; the
// author can appeal and get it restored; reporters with many rejected notices are flagged.
//
// Reportable content is declared by table: taking it down sets a "hidden at" column, restoring
// clears it.
package lgpdtakedown

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	"github.com/jeffersongoncalves/laravel-go-privacy"
)

// Category is what a notice reports.
type Category string

const (
	SexualExploitation   Category = "sexual_exploitation"
	SexualAbuse          Category = "sexual_abuse"
	Kidnapping           Category = "kidnapping"
	Grooming             Category = "grooming"
	Violence             Category = "violence"
	SelfHarm             Category = "self_harm"
	Bullying             Category = "bullying"
	Gambling             Category = "gambling"
	PredatoryAdvertising Category = "predatory_advertising"
	Other                Category = "other"
)

var (
	categories = []Category{SexualExploitation, SexualAbuse, Kidnapping, Grooming, Violence, SelfHarm, Bullying,
		Gambling, PredatoryAdvertising, Other}
	grave = []Category{SexualExploitation, SexualAbuse, Kidnapping, Grooming}
)

// IsGrave reports a category to remove and report to the authorities (Lei 15.211/2025, art. 27;
// Decreto 12.880/2026, arts. 36 and 37).
func (c Category) IsGrave() bool { return slices.Contains(grave, c) }

// Role is who sends the notice.
type Role string

const (
	Victim Role = "victim"
	// Representative is a parent, guardian or legal representative of the victim.
	Representative   Role = "representative"
	PublicProsecutor Role = "public_prosecutor"
	// Entity defends the rights of children and adolescents.
	Entity Role = "entity"
	User   Role = "user"
)

var roles = []Role{Victim, Representative, PublicProsecutor, Entity, User}

// BypassesCourtOrder reports notices that oblige removal without a court order (art. 29).
func (r Role) BypassesCourtOrder() bool { return r != User }

// Statuses.
const (
	Open     = "open"
	Removed  = "removed"
	Rejected = "rejected"
)

// Report is a stored notice.
type Report struct {
	ID              int64
	ContentType     string
	ContentID       string
	ReporterType    *string
	ReporterID      *string
	ReporterName    string
	ReporterEmail   string
	ReporterRole    Role
	Category        Category
	Description     *string
	ReporterFlagged bool
	// Status is Open, Removed or Rejected.
	Status              string
	Decision            *string
	Automated           bool
	DecidedAt           *time.Time
	AuthorityReportedAt *time.Time
	AuthorityProtocol   *string
	RetainUntil         *time.Time
	AuthorNotifiedAt    *time.Time
	AppealUntil         *time.Time
	Appeal              *string
	AppealedAt          *time.Time
	AppealDecision      *string
	AppealDecidedAt     *time.Time
	RestoredAt          *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (Report) TableName() string { return "lgpd_content_reports" }

func (r Report) IsGrave() bool { return r.Category.IsGrave() }
func (r Report) OwesAuthorityReport() bool {
	return r.IsGrave() && r.Status == Removed && r.AuthorityReportedAt == nil
}
func (r Report) CanAppeal() bool {
	return r.Status == Removed && r.AppealedAt == nil && (r.AppealUntil == nil || r.AppealUntil.After(time.Now()))
}
func (r Report) AwaitsAppealDecision() bool { return r.AppealedAt != nil && r.AppealDecidedAt == nil }

// Reportable is content users can report, stored in Table: taking it down sets HiddenAt to now,
// restoring clears it. Author names the column holding the author's id, to tell them (art. 30).
type Reportable struct {
	Table, HiddenAt string
	// Key defaults to id.
	Key    string
	Author string
}

func (c Reportable) key() string {
	if c.Key == "" {
		return "id"
	}
	return c.Key
}

// id is the id as the column most likely holds it: an integer when it parses as one.
func id(value string) any {
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		return n
	}
	return value
}

func (c Reportable) row(contentID string) *db.Query {
	return db.Table(c.Table).Where(c.key(), "=", id(contentID))
}

func (c Reportable) setHidden(ctx context.Context, contentID string, at any) error {
	_, err := c.row(contentID).Update(ctx, db.Values{c.HiddenAt: at})
	return err
}

// Config is the package config.
type Config struct {
	// Reportables by type name (post, comment...).
	Reportables map[string]Reportable
	// RemoveGraveImmediately: LGPD_TAKEDOWN_REMOVE_GRAVE_IMMEDIATELY, default true.
	RemoveGraveImmediately bool
	// Retention of the evidence after removal (Marco Civil, art. 27, §§ 2 and 3), default 6 months.
	Retention privacy.Period
	// AppealWindow is the time the author has to appeal (art. 30), default 30 days.
	AppealWindow privacy.Period
	// Reporters with AbuseRejected rejected notices within AbuseWithin are flagged (5 in 30 days).
	AbuseRejected int
	AbuseWithin   privacy.Period
	// Route (LGPD_TAKEDOWN_ROUTE) is the path of the public notice endpoint; empty = no endpoint.
	Route string
	// UserKind is the reporter kind of a logged-in user (auth.ID); default User.
	UserKind string
}

// DefaultConfig is the package defaults.
func DefaultConfig() Config {
	return Config{RemoveGraveImmediately: true, Retention: privacy.Months(6), AppealWindow: privacy.Days(30),
		AbuseRejected: 5, AbuseWithin: privacy.Days(30), UserKind: "User"}
}

// Package registers the migration, the commands, a daily prune and the notice endpoint.
type Package struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure, config: DefaultConfig()}
	for _, c := range configure {
		c(&p.config)
	}
	return p
}

// Register reads LGPD_TAKEDOWN_*, adds the migration, the commands, the daily prune and, with a
// Route, POST <route> (web group, named lgpd.takedown).
func (p *Package) Register(app *laravel.Registrar) error {
	cfg := DefaultConfig()
	cfg.RemoveGraveImmediately = app.Env().Bool("LGPD_TAKEDOWN_REMOVE_GRAVE_IMMEDIATELY", true)
	cfg.Route = app.Env().String("LGPD_TAKEDOWN_ROUTE", "")
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(&TakedownCommand{}, PruneCommand{})
	app.Schedule(func(_ context.Context, s *schedule.Schedule) {
		s.Call("lgpd:takedown-prune", func(ctx context.Context) error {
			_, err := Prune(ctx)
			return err
		}).Daily()
	})
	if cfg.Route != "" {
		app.Web(func(route *routing.Router, _ *config.Config) {
			route.Post("/"+strings.Trim(cfg.Route, "/"), p.StoreNotice).Name("lgpd.takedown")
		})
	}
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

func now(ctx context.Context) time.Time { return date.Now(ctx).UTC() }

func later(ctx context.Context, p privacy.Period) time.Time {
	return now(ctx).AddDate(p.Years, p.Months, p.Days)
}

func (p *Package) reportable(kind string) (Reportable, error) {
	c, ok := p.config.Reportables[kind]
	if !ok {
		return Reportable{}, web.Errorf(http.StatusNotFound, "[%s] is not reportable content.", kind)
	}
	return c, nil
}

// ponytail: shape check only (one @, a dotted domain); deliverability is the app's job.
func validEmail(email string) bool {
	user, domain, ok := strings.Cut(email, "@")
	return ok && user != "" && !strings.Contains(domain, "@") && strings.Contains(domain, ".") &&
		!strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".")
}

// Notice is a notice. Content is a reportable type name (Kind) and the content's id.
type Notice struct {
	Content     privacy.Subject
	Name, Email string
	Role        Role
	Category    Category
	Description string
	// Reporter is the logged-in user who sent it, if any.
	Reporter *privacy.Subject
}

// Report records a notice. Grave categories are removed at once (unless disabled). Errors are
// *web.Error: 422 without a name or a valid email (art. 29, § 2), 404 for an unknown content type
// or a missing content.
func (p *Package) Report(ctx context.Context, n Notice) (Report, error) {
	email := strings.ToLower(strings.TrimSpace(n.Email))
	if strings.TrimSpace(n.Name) == "" || !validEmail(email) {
		return Report{}, web.Errorf(http.StatusUnprocessableEntity, "Notices must identify the reporter (Lei 15.211/2025, art. 29, § 2).")
	}
	content, err := p.reportable(n.Content.Kind)
	if err != nil {
		return Report{}, err
	}
	exists, err := content.row(n.Content.ID).Exists(ctx)
	if err != nil {
		return Report{}, err
	}
	if !exists {
		return Report{}, web.Errorf(http.StatusNotFound, "Content not found.")
	}
	flagged, err := p.IsAbusiveReporter(ctx, email)
	if err != nil {
		return Report{}, err
	}
	r := Report{ContentType: n.Content.Kind, ContentID: n.Content.ID, ReporterName: strings.TrimSpace(n.Name),
		ReporterEmail: email, ReporterRole: n.Role, Category: n.Category, ReporterFlagged: flagged, Status: Open}
	if n.Description != "" {
		r.Description = &n.Description
	}
	if n.Reporter != nil {
		r.ReporterType, r.ReporterID = &n.Reporter.Kind, &n.Reporter.ID
	}
	if err := model.Create(ctx, &r); err != nil {
		return Report{}, err
	}
	if n.Category.IsGrave() && p.config.RemoveGraveImmediately {
		err = p.Remove(ctx, &r, "Removed when reported: apparent violation under Lei 15.211/2025, art. 27.", true)
	}
	return r, err
}

// ErrDecided is returned when deciding a notice twice.
var ErrDecided = errors.New("lgpdtakedown: this notice was already decided")

// Remove takes the content down (hidden, kept as evidence until RetainUntil); the author may
// appeal until AppealUntil.
func (p *Package) Remove(ctx context.Context, r *Report, decision string, automated bool) error {
	if r.Status != Open {
		return ErrDecided
	}
	if content, err := p.reportable(r.ContentType); err == nil {
		if err := content.setHidden(ctx, r.ContentID, now(ctx)); err != nil {
			return err
		}
	}
	return model.Update(ctx, r, db.Values{"status": Removed, "decision": decision, "automated": automated,
		"decided_at": now(ctx), "retain_until": later(ctx, p.config.Retention), "appeal_until": later(ctx, p.config.AppealWindow)})
}

// Reject keeps the content up.
func Reject(ctx context.Context, r *Report, decision string, automated bool) error {
	if r.Status != Open {
		return ErrDecided
	}
	return model.Update(ctx, r, db.Values{"status": Rejected, "decision": decision, "automated": automated, "decided_at": now(ctx)})
}

// ReportedToAuthority records the report to the authorities; protocol may be empty.
func ReportedToAuthority(ctx context.Context, r *Report, protocol string) error {
	var p *string
	if protocol != "" {
		p = &protocol
	}
	return model.Update(ctx, r, db.Values{"authority_reported_at": now(ctx), "authority_protocol": p})
}

// AuthorNotified records that the author was told about the removal.
func AuthorNotified(ctx context.Context, r *Report) error {
	return model.Update(ctx, r, db.Values{"author_notified_at": now(ctx)})
}

// Author returns the author's id, from the content's Author column ("" without one).
func (p *Package) Author(ctx context.Context, r Report) (string, error) {
	content, err := p.reportable(r.ContentType)
	if err != nil || content.Author == "" {
		return "", err
	}
	ids, err := content.row(r.ContentID).Pluck[any](ctx, content.Author)
	if err != nil || len(ids) == 0 || ids[0] == nil {
		return "", err
	}
	return fmt.Sprint(ids[0]), nil
}

// ErrCannotAppeal is returned for a removal that was not removed, already appealed or past its window.
var ErrCannotAppeal = errors.New("lgpdtakedown: this removal cannot be appealed: it was not removed, was already appealed or the window closed")

// FileAppeal records the author's appeal of the removal (art. 30).
func FileAppeal(ctx context.Context, r *Report, text string) error {
	if !r.CanAppeal() {
		return ErrCannotAppeal
	}
	return model.Update(ctx, r, db.Values{"appeal": text, "appealed_at": now(ctx)})
}

// DecideAppeal decides the appeal; restore puts the content back online.
func (p *Package) DecideAppeal(ctx context.Context, r *Report, restore bool, decision string) error {
	if !r.AwaitsAppealDecision() {
		return errors.New("lgpdtakedown: there is no appeal waiting for a decision")
	}
	var restored *time.Time
	if restore {
		if content, err := p.reportable(r.ContentType); err == nil {
			if err := content.setHidden(ctx, r.ContentID, nil); err != nil {
				return err
			}
		}
		at := now(ctx)
		restored = &at
	}
	return model.Update(ctx, r, db.Values{"appeal_decision": decision, "appeal_decided_at": now(ctx), "restored_at": restored})
}

// ExtendRetention keeps the evidence longer (a court or authority asked).
func ExtendRetention(ctx context.Context, r *Report, until time.Time) error {
	return model.Update(ctx, r, db.Values{"retain_until": until.UTC()})
}

// IsAbusiveReporter reports AbuseRejected or more rejected notices within AbuseWithin.
func (p *Package) IsAbusiveReporter(ctx context.Context, email string) (bool, error) {
	w := p.config.AbuseWithin
	since := now(ctx).AddDate(-w.Years, -w.Months, -w.Days)
	n, err := model.Query[Report]().WhereEq("reporter_email", strings.ToLower(strings.TrimSpace(email))).
		WhereEq("status", Rejected).Where("decided_at", ">=", since).Count(ctx)
	return n >= p.config.AbuseRejected, err
}

// OpenReports returns the notices not decided yet.
func OpenReports(ctx context.Context) ([]Report, error) {
	return model.Query[Report]().WhereEq("status", Open).OrderBy("id").Get(ctx)
}

// OwingAuthorityReport returns the removed grave content not reported to the authorities yet.
func OwingAuthorityReport(ctx context.Context) ([]Report, error) {
	return model.Query[Report]().WhereEq("status", Removed).WhereIn("category", grave).
		WhereNull("authority_reported_at").OrderBy("id").Get(ctx)
}

// AwaitingAppealDecision returns the appeals not decided yet, oldest first.
func AwaitingAppealDecision(ctx context.Context) ([]Report, error) {
	return model.Query[Report]().WhereNotNull("appealed_at").WhereNull("appeal_decided_at").OrderBy("appealed_at").Get(ctx)
}

// Prune deletes the notices past RetainUntil, unless an appeal is still undecided, and returns how many.
func Prune(ctx context.Context) (int64, error) {
	return model.Query[Report]().WhereNotNull("retain_until").Where("retain_until", "<=", now(ctx)).
		WhereGroup(func(q *model.Builder[Report]) *model.Builder[Report] {
			return q.WhereNull("appealed_at").OrWhereGroup(func(q *model.Builder[Report]) *model.Builder[Report] {
				return q.WhereNotNull("appeal_decided_at")
			})
		}).Delete(ctx)
}

// NoticeForm is what the endpoint takes.
type NoticeForm struct {
	Type        string   `json:"type"`
	ID          any      `json:"id"`
	Name        string   `json:"name"`
	Email       string   `json:"email"`
	Role        Role     `json:"role"`
	Category    Category `json:"category"`
	Description string   `json:"description"`
}

// StoreNotice is the public notice channel (arts. 28 and 29, § 3): POST {type, id, name, email,
// role, category, description?} answers 201 {"id", "status"}; 422 for a bad body or reporter,
// 404 for unknown content.
func (p *Package) StoreNotice(r *web.Request) *web.Response {
	form, err := r.JSON[NoticeForm]()
	if err != nil {
		return web.Abortf(http.StatusUnprocessableEntity, "Send a JSON notice.")
	}
	if !slices.Contains(roles, form.Role) || !slices.Contains(categories, form.Category) {
		return web.Abortf(http.StatusUnprocessableEntity, "Unknown role or category.")
	}
	if len(form.Name) > 255 || len(form.Email) > 255 || len(form.Description) > 5000 {
		return web.Abortf(http.StatusUnprocessableEntity, "A field is too long.")
	}
	var contentID string
	switch v := form.ID.(type) {
	case string:
		contentID = v
	case float64:
		contentID = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return web.Abortf(http.StatusUnprocessableEntity, "The id is required.")
	}
	var reporter *privacy.Subject
	if user := auth.ID(r); user != "" {
		reporter = &privacy.Subject{Kind: p.config.UserKind, ID: user}
	}
	report, err := p.Report(r, Notice{Content: privacy.Subject{Kind: form.Type, ID: contentID}, Name: form.Name,
		Email: form.Email, Role: form.Role, Category: form.Category, Description: form.Description, Reporter: reporter})
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]any{"id": report.ID, "status": report.Status}).WithStatus(http.StatusCreated)
}

// TakedownCommand is lgpd:takedown [--json]: open notices, authority reports pending, appeals
// awaiting a decision.
type TakedownCommand struct{ json bool }

func (*TakedownCommand) Name() string { return "lgpd:takedown" }
func (*TakedownCommand) Description() string {
	return "List open notices, pending authority reports and appeals"
}
func (c *TakedownCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&c.json, "json", false, "Print JSON")
}
func (c *TakedownCommand) Run(ctx context.Context, out *console.Console) error {
	names := []string{"open", "authority_report_pending", "appeals"}
	var sections [3][]Report
	var err error
	for i, list := range []func(context.Context) ([]Report, error){OpenReports, OwingAuthorityReport, AwaitingAppealDecision} {
		if sections[i], err = list(ctx); err != nil {
			return err
		}
	}
	if c.json {
		all := map[string][]map[string]any{}
		for i, name := range names {
			all[name] = []map[string]any{}
			for _, r := range sections[i] {
				all[name] = append(all[name], map[string]any{"id": r.ID, "category": r.Category,
					"content": r.ContentType + "#" + r.ContentID, "reported_at": r.CreatedAt})
			}
		}
		b, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			return err
		}
		out.Line(string(b))
		return nil
	}
	for i, name := range names {
		out.Linef("%s: %d", name, len(sections[i]))
		for _, r := range sections[i] {
			out.Linef("  #%d %s %s#%s", r.ID, r.Category, r.ContentType, r.ContentID)
		}
	}
	return nil
}

// PruneCommand is lgpd:takedown-prune.
type PruneCommand struct{}

func (PruneCommand) Name() string        { return "lgpd:takedown-prune" }
func (PruneCommand) Description() string { return "Delete notices past their evidence retention" }
func (PruneCommand) Run(ctx context.Context, out *console.Console) error {
	n, err := Prune(ctx)
	if err != nil {
		return err
	}
	out.Infof("%d notice(s) deleted.", n)
	return nil
}

// Migrations creates lgpd_content_reports; Register adds it.
var Migrations = []db.Migration{{Name: "2026_12_07_500000_create_lgpd_content_reports_table", Run: func(ctx context.Context) error {
	return schema.Create(ctx, "lgpd_content_reports", func(t *schema.Blueprint) {
		t.ID()
		t.String("content_type")
		t.String("content_id")
		t.String("reporter_type").Nullable()
		t.String("reporter_id").Nullable()
		t.String("reporter_name")
		t.String("reporter_email").Index()
		t.String("reporter_role").Length(20)
		t.String("category").Length(30)
		t.Text("description").Nullable()
		t.Boolean("reporter_flagged").Default(false)
		t.String("status").Length(10).Default("open")
		t.Text("decision").Nullable()
		t.Boolean("automated").Default(false)
		t.Timestamp("decided_at").Nullable()
		t.Timestamp("authority_reported_at").Nullable()
		t.String("authority_protocol").Nullable()
		t.Timestamp("retain_until").Nullable()
		t.Timestamp("author_notified_at").Nullable()
		t.Timestamp("appeal_until").Nullable()
		t.Text("appeal").Nullable()
		t.Timestamp("appealed_at").Nullable()
		t.Text("appeal_decision").Nullable()
		t.Timestamp("appeal_decided_at").Nullable()
		t.Timestamp("restored_at").Nullable()
		t.Timestamps()
		t.Index("content_type", "content_id")
	})
}}}
