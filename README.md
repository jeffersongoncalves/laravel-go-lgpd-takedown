![Laravel Go LGPD Takedown](banners/laravel-go-lgpd-takedown.png)

# Laravel Go LGPD Takedown

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-lgpd-takedown?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-lgpd-takedown/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-lgpd-takedown/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-lgpd-takedown/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-lgpd-takedown?style=flat-square)](LICENSE.md)

Notice and takedown for children and adolescents (ECA Digital, Lei 15.211/2025, arts. 27 to 30) for [Laravel for Go](https://go.laravel.com): notices must identify the reporter; apparent exploitation, sexual abuse, kidnapping or grooming is taken down at once and owes a report to the authorities; removed content is hidden but kept as evidence for a retention period; the author can appeal and get it restored; reporters with many rejected notices are flagged.

Go port of [jeffersongoncalves/laravel-lgpd-takedown](https://github.com/jeffersongoncalves/laravel-lgpd-takedown).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-lgpd-takedown
```

Reportable content is declared by table: taking it down sets a "hidden at" column, restoring clears it.

```go
import "github.com/jeffersongoncalves/laravel-go-lgpd-takedown"

laravel.Options{
	Packages: []laravel.Package{lgpdtakedown.New(func(cfg *lgpdtakedown.Config) {
		cfg.Reportables = map[string]lgpdtakedown.Reportable{
			"post": {Table: "posts", HiddenAt: "taken_down_at", Author: "user_id"},
		}
	})},
}
```

| Env | Default | |
|---|---|---|
| `LGPD_TAKEDOWN_REMOVE_GRAVE_IMMEDIATELY` | `true` | Grave categories go down when reported |
| `LGPD_TAKEDOWN_ROUTE` | | Path of the public `POST` notice endpoint (web group); empty = none |

`Config` also holds the evidence retention (6 months, Marco Civil art. 27), the appeal window (30 days) and the abuse threshold (5 rejected notices in 30 days). The daily `lgpd:takedown-prune` deletes notices past their retention.

## Usage

```go
takedown := lgpdtakedown.From(r)

report, err := takedown.Report(r, lgpdtakedown.Notice{
	Content: privacy.Subject{Kind: "post", ID: "42"}, Name: "Ana", Email: "ana@example.com",
	Role: lgpdtakedown.Representative, Category: lgpdtakedown.Grooming,
}) // grave: removed at once; err is a *web.Error (422 / 404) for bad notices

lgpdtakedown.ReportedToAuthority(r, &report, "SaferNet-1")
takedown.Author(r, report)                         // "7": tell them (art. 30)
lgpdtakedown.FileAppeal(r, &report, "It was a family photo")
takedown.DecideAppeal(r, &report, true, "Restored") // restore = clear the hidden column

takedown.Remove(r, &other, "Bullying", false)       // or lgpdtakedown.Reject
lgpdtakedown.OwingAuthorityReport(r)
```

The endpoint takes `{"type", "id", "name", "email", "role", "category", "description"?}` and answers `201 {"id", "status"}`.

```bash
your-app lgpd:takedown [--json]
your-app lgpd:takedown-prune
```

Errors come back as `error` (deciding twice, appealing out of the window, query errors). Differences from the PHP package: no Blade form or notifications; content is declared by table, not by model trait.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
