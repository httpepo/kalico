# Kalico — job-engine

Autonomous, 100% local job search & application engine, shipped as a single Go
binary (`job-engine`). It collects remote and targeted on-site tech jobs from
public ATS endpoints and open job boards, filters them against an immutable
candidate profile, compiles ATS-proof tailored resumes with Typst and applies on
its own — up to 20 applications a day, with zero paid APIs.

> **Status: skeleton.** The command tree is wired, but every command is still a stub.

## Requirements

- Go 1.24+ — `brew install go`
- Later stages: Typst, Poppler (`pdftotext`), Ollama and Google Chrome —
  `brew install typst poppler ollama`

## Getting started

```bash
make tidy               # first time only: resolves dependencies and writes go.sum
make build              # -> bin/job-engine (CGO_ENABLED=0)
./bin/job-engine --help
make check              # gofmt + go vet + tests
make build-all          # macOS arm64/amd64 + Linux amd64/arm64
```

Your personal configuration sits next to the versioned examples and is
git-ignored — never commit your CV:

```bash
cp config/master_cv.example.yaml     config/master_cv.yaml
cp config/profile_rules.example.yaml config/profile_rules.yaml
cp config/qa_memory.example.yaml     config/qa_memory.yaml
```

## Commands

| Command | Purpose |
| --- | --- |
| `onboard` | Create `data/`, copy the example configs, initialize the database, check dependencies |
| `sync-visa-db --csv <file>` | Import the USCIS H-1B Employer Data Hub CSV (yearly) |
| `collect` | Fetch postings from ATS endpoints and remote boards, apply `profile_rules.yaml` (hourly) |
| `match --limit 20` | Matching funnel + local LLM auditor, then compile the tailored resumes |
| `apply --daemon` | Apply after the pre-flight check, one job every 20–40 min, up to 20/day |
| `status` | Pipeline counters and today's quota |

## Layout

```text
cmd/job-engine/        entry point
internal/cli/          Cobra command tree
internal/config/       loaders for config/*.yaml
internal/db/           SQLite schema, migrations, job state, cooldowns, visa sponsors
internal/collector/    ATS and remote board fetchers, slug discovery
internal/rules/        profile_rules.yaml evaluator (freshness, geo, language, visa)
internal/matcher/      MinHash/LSH, negative gate, Tversky, BM25F + RRF, LLM auditor
internal/llm/          Ollama client (embeddings, two-step audit, Q&A)
internal/resume/       top-third tailoring, Typst compiler, pdftotext check
internal/mail/         IMAP verification codes and confirmations, SMTP applications
internal/applicator/   pre-flight check, go-rod adapters, circuit breaker
config/                user-editable YAML (*.example.yaml versioned, your copies git-ignored)
config/templates/      Typst resume template
data/                  runtime state: jobs.db, browser_profile/, resumes/ (git-ignored)
```
