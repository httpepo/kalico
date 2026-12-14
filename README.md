# Kalico — job-engine

Autonomous, 100% local job search & application engine, shipped as a single Go
binary (`job-engine`). It collects remote and targeted on-site tech jobs from
public ATS endpoints and open job boards, filters them against an immutable
candidate profile, compiles ATS-proof tailored resumes with Typst and applies on
its own — at the pace you set (20 applications a day by default), with zero paid APIs. Everything runs on
your machine: SQLite for state, Ollama for the AI, your Chrome for the forms.

```text
collect (hourly)                        match                                  apply --daemon
ATS APIs + job boards ─► rules engine ─► dedup ─► gate/Tversky ─► BM25F+embeddings ─► LLM auditor ─► Typst resume ─► e-mail / ATS form
(Greenhouse, Lever,      same-day, <4h,  MinHash   must-have      RRF, <4h boost,       4 categories                (pre-flight, IMAP
 Ashby, Workable, ...)   geo, language,  + LSH     coverage ≥75%  cross-encoder                                      codes, breaker)
                         visa
```

## Requirements

- macOS (Apple Silicon or Intel) or Linux
- `brew install go typst poppler ollama` (Go 1.24+, `typst`, `pdftotext`, Ollama 0.4+)
- Google Chrome (or Chromium). Without it, go-rod downloads its own Chromium on first use.
- Local models: `ollama pull qwen3:8b && ollama pull qwen3-embedding:0.6b` (Ollama 0.40+;
  keep it running with `brew services start ollama`). The example `engine.yaml` gives
  them a 16 GB budget (`llm.memory_budget_gb`): `onboard` loads both, shows the real
  footprint and checks that 100% sits in fast memory (§4); `qwen3:14b` needs a larger budget.
- A **dedicated** mailbox for the engine with an app password (IMAP + SMTP)
- Optional: `brew install pandoc` — Word copy of the resume for the rare forms that refuse PDF

## Setup

```bash
make tidy                       # first build only: adds modernc.org/sqlite and writes go.sum
make check && make build        # gofmt + vet + tests, then bin/job-engine (CGO_ENABLED=0, signed on macOS)
./bin/job-engine onboard        # creates data/, copies config/*.example.yaml, checks everything
```

`onboard` copies the examples to `config/master_cv.yaml`, `profile_rules.yaml`,
`qa_memory.yaml` and `engine.yaml` (all git-ignored — your CV never goes to git)
and refuses to call them ready while they still hold placeholders. Then:

1. **`config/master_cv.yaml`** — the single source of truth: identity, titles you
   accept, skills (with aliases), experience bullets. The AI may only select and
   reorder what is here; every technology it cites is checked against this file.
2. **`config/qa_memory.yaml`** — fixed answers for knockout questions (work
   authorization, sponsorship, notice period, salary, time zone...). Matched by
   phrase, answered verbatim, never by the model. An entry with `companies` answers
   only on those companies' jobs (a motivation answer written for one company), and the
   model never sees it on another company's form.
3. **`config/profile_rules.yaml`** — freshness (same day or an age window, ≤4h
   boost, timezone), on-site cities or whole countries (each with its visa rule and
   blocked terms), remote regions/languages/blocked terms, Brazil big-company list,
   salary floors per currency, what to do with geo reviews, requirements to ignore,
   stack must-haves and the negative gate.
4. **`config/engine.yaml`** — paths, seed company slugs, sources, Ollama models,
   mailbox, browser and every constant of the documentation (all optional).
   The mail password is never stored there: export `JOB_ENGINE_MAIL_PASSWORD`
   or, better (works under launchd), keep it in the macOS Keychain:

   ```bash
   security add-generic-password -s job-engine-mail -a engine -w   # prompts for the app password
   # engine.yaml → mail.password_command: "security find-generic-password -s job-engine-mail -w"
   ```

```bash
./bin/job-engine onboard --pull-models --check-mail     # pulls missing models, tests the IMAP login
./bin/job-engine sync-visa-db --csv 'data/h1b_*.csv'    # USCIS H-1B Employer Data Hub export(s), yearly
```

Optional, for extra skill synonyms (§3): on [esco.ec.europa.eu](https://esco.ec.europa.eu/en/use-esco/download)
pick version "ESCO dataset - v1.2.1", content "classification", language "en", file type "csv";
the download link arrives by e-mail. Unzip it and copy `skills_en.csv` to `data/esco/` —
`onboard` reports how many synonyms it adds (44 with the built-in vocabulary on v1.2.1;
your CV's skills and aliases can add a few more).

## Daily use

```bash
./bin/job-engine collect                 # fetch + rules + dedup; --source remoteok to run one source
./bin/job-engine match --limit 20        # rank, audit, compile resumes into data/resumes/
./bin/job-engine apply --dry-run         # fill the next form without submitting; screenshot in data/logs/
./bin/job-engine apply                   # one real application (or --job 42)
./bin/job-engine requeue 42              # after a fix: FAILED job 42 back in the queue (--failed: all of them);
                                         # a REJECTED job 42 goes back to matching
./bin/job-engine mark-applied 42         # you applied to job 42 by hand: SUBMITTED, company cooldown
./bin/job-engine status                  # quota, pipeline, queue, failed jobs, applications, sources, breakers
./bin/job-engine status --review         # jobs the auditor left for you (REVIEW_GEO, GAP_PARTIAL)
```

Run a few `--dry-run`s first and look at the screenshots before letting it submit.

### Unattended (macOS)

```bash
./bin/job-engine launchd install         # run from the project directory
./bin/job-engine launchd print           # see the plists first, if you prefer
./bin/job-engine launchd uninstall
```

This writes and loads two LaunchAgents in `~/Library/LaunchAgents`:

- `com.jobengine.collect` — keeps `cycle --every 3600s` alive: `collect`, then `match --limit 20`,
  every hour (`launchd install --interval 600` for every 10 minutes)
- `com.jobengine.apply` — keeps `apply --daemon` alive: one application every
  `application.min/max_interval_minutes` (random jitter, 20–40 min by default), freshest
  (<4h) first, at most `application.max_per_day` per local day (20 by default)

The cycle keeps its own timer (launchd skips `StartInterval` runs that fall while
the Mac sleeps). While on AC power both agents keep the Mac awake
(`application.keep_awake`, `caffeinate -s`); each collection and application also
holds `caffeinate -i`. Both restart by themselves when `bin/job-engine` or a file in
`config/` changes. Logs go to `data/logs/collect.log` and `data/logs/apply.log`; a
paused adapter is also reported in `data/logs/alerts.log`.

On Linux, use `launchd print` as a reference for a cron entry or a systemd timer:

```cron
0 * * * *  cd ~/kalico && ./bin/job-engine collect; ./bin/job-engine match --limit 20
@reboot    cd ~/kalico && ./bin/job-engine apply --daemon >> data/logs/apply.log 2>&1
```

## macOS app

`macos/` holds Kalico.app, a SwiftUI shell over `job-engine` (macOS 26 or later, Xcode 26
or later). It runs `bin/job-engine` from the project folder and changes nothing by itself.

```bash
make build                               # the app needs bin/job-engine
macos/scripts/bundle.sh                  # builds macos/build/Kalico.app, signed like job-engine
open macos/build/Kalico.app              # or copy it to /Applications
```

- **Menu bar**: today's applications against the cap, the next application, the alerts
  (jobs to review, FAILED jobs, adapters paused by the breaker), Pause or Resume.
- **Window**: Overview (counts per status, quota, sources, breakers, pause, LLM models and
  whether the server answers), Review (send a job back to the queue, or record that you
  applied by hand), Failed (the reason, the requeues and the failure screenshot), and
  Applications (open the resume that was sent).
- **Settings**: the project folder (`~/Developer/Kalico` by default) and the refresh
  interval (10 s). The app also refreshes when `data/jobs.db` changes.

Pause and resume work without the app too:

```bash
./bin/job-engine pause                   # the apply daemon finishes the application in progress and waits
./bin/job-engine resume
./bin/job-engine status --json           # what the app reads: one JSON object, "schema": 1
```

`swift test` in `macos/` decodes `internal/cli/testdata/status.golden.json`, the file
`go test ./internal/cli` writes (`-update` rewrites it after a change to `status --json`).
`macos/scripts/parity.sh <project>` checks that the app's totals match `status`.

## How it decides

**Collect.** Greenhouse (list, then details of relevant titles only), Lever
(US, then EU), Ashby, Workable, SmartRecruiters, Recruitee, Personio, Teamtailor,
Himalayas, RemoteOK, Jobicy (1 req/s), Arbeitnow, Working Nomads, We Work
Remotely, Hacker News "Who is hiring?" and Remotive (≤4 calls/day). Requests run
concurrently with per-host rate limits. Each ATS waits `min_interval_minutes` (25 by
default) between runs, even when a restart starts a cycle early, and a source that
answers 429 is left alone for `sources.rate_limit_cooldown_minutes` (240), across
restarts and forced runs. New company slugs come from the Common
Crawl index every 7 days; boards that 404 three times are retired, quiet boards
are polled daily instead of hourly. For board postings the engine follows the
"Apply" link to the employer's own ATS form (never on Himalayas, whose pages
answer with a challenge and whose terms ask to keep its link), or picks up the
application e-mail when the posting asks for one ("send your CV to jobs@...").
Board postings also teach new company boards: one that links to an ATS
registers that board, and the company of a relevant posting without such a link
is looked up by name on the four ATS APIs (one request each, at most 10 companies
per collection, a company without board is not looked up again for 30 days; never
for Himalayas). `boards discovered` counts the boards learned all three ways.

**Rules** (`profile_rules.yaml`): published today in your timezone, or within
`max_age_hours` (date-only sources use the first time the engine saw the job),
on-site only in the allowed cities, or anywhere in a country listed without a city
(each entry may require H-1B history in the USCIS table or a sponsorship mention,
and may block terms such as "US Citizen Only" unless sponsorship is offered), remote
only in allowed regions/languages (offline language detection), no blocked terms,
Brazil-remote only at whitelisted companies, at least one must-have stack term, and
a posted salary range starting at or above `salary_floor` for its currency (monthly
×12, hourly ×2080; postings without a salary pass). A posting that names a country
but no city or workplace ("Brasil") is judged by that country's remote rules.

**Match.** MinHash/LSH dedup (Jaccard ≥ 0.80, keeps the copy collected from the
employer's ATS, then the newest posting; jobs skipped by the rules keep their
reason) → negative gate (React Native, Flutter, Kotlin... as the main stack) →
hard requirements the CV does not meet (a degree above the CV's, or a required
certification; "or equivalent experience" never blocks) → skill ontology (Apple
synonyms, optional ESCO) → Tversky (α 0.1, β 0.9) and weighted must-have coverage
≥ 75%, without the requirements listed in `ignored_gaps` → jobs without an automatic channel are set
aside → BM25F (title 4×, requirements 2×, company 0.3×) fused with Ollama
embeddings by RRF (k = 60), ×1.25 when ≤4h old → optional cross-encoder (top 60
→ 35) → two-step LLM auditor (free-text analysis, then temperature-0 JSON) with
deterministic checks: `ALTA_ADERENCIA` (queued, resume compiled),
`REVISAO_MANUAL_GEO` (queued too when the posting's language is in
`geo_review.apply_languages`, hoping for visa sponsorship; otherwise left for you),
`GAP_PARCIAL`, `REJEITADA`. The auditor is told never to count `ignored_gaps`.

**Resume.** A title from your list (or, for a job that involves iOS, the job's
own title cleaned of locations and codes, never with a word it lacks), a
two-line summary built from facts in the
CV (a business domain the CV never mentions, such as "privacy", sends it back to
the CV's own summary), exactly the CV skills the job asks for however many, with
the alias the job uses ("Swift Concurrency (async/await)"), the most relevant
existing bullets, and the `resume.max_projects` projects of `master_cv.yaml`
closest to the job. Skills the job asks for that the CV lacks, and every other
tailoring correction, come back as warnings in the application e-mail. Single-column Typst template, plain-text contact line, verified with
`pdftotext` and < 2.5 MB.

**Apply.** Channel priority: direct e-mail (SMTP, short letter + PDF) → ATS form
on a whitelisted host (`boards.greenhouse.io`, `job-boards.greenhouse.io`,
`jobs.lever.co`, `jobs.ashbyhq.com`, `apply.workable.com`, `*.recruitee.com`,
`*.jobs.personio.de`/`.com`, `*.teamtailor.com`). Pre-flight skips
stale jobs, companies applied to in the last 120 days, account walls (Workday,
Taleo, iCIMS, SuccessFactors, BrassRing, LinkedIn, Indeed, Wellfound, Gupy...),
visible CAPTCHA/Turnstile/Arkose challenges (also when one shows after the submit
click, as Lever's hCaptcha does: never solved, `SKIPPED_CAPTCHA`), identity checks
(CLEAR), login walls, video/test requirements and more than 2 required free-text
questions.
Forms are filled by label with human typing (45–110 ms per key; a field the page
changed meanwhile, as Lever does when it reads the resume, is typed again), honeypots
are never touched, diversity questions (English or Portuguese) are declined, "how did
you hear about us" takes the company's site, else Other, else any option but a
referral, salary expectations come from `salary_floor` (the greater of the floor
and the start of the posted range, in the currency and period the question asks;
an answer below the floor, from any source, skips the job), dropdowns are answered by clicking the matching option, unknown
fields go to the local model through Chrome's Accessibility Tree and are only
used with confidence ≥ 0.80. Greenhouse security codes (English or Portuguese)
are read from the mailbox (every 5 s, up to 2 min); confirmation e-mails turn `SUBMITTED` into
`CONFIRMED`. Three consecutive failures on one ATS pause that adapter for 24 h
(`status --reset-breakers` resumes it).

## Statuses

`NEW` → `QUEUED` → `SUBMITTED` → `CONFIRMED`, or one of `SKIPPED_RULES`,
`DUPLICATE`, `REJECTED`, `REVIEW_GEO`, `GAP_PARTIAL`, `SKIPPED_COOLDOWN`,
`SKIPPED_DOMAIN`, `SKIPPED_CAPTCHA`, `SKIPPED_LOGIN`, `SKIPPED_MEDIA`,
`SKIPPED_TEXTAREAS`, `SKIPPED_LOW_CONFIDENCE`, `SKIPPED_CLOSED`, `SKIPPED_FORMAT`, `FAILED`.
`FAILED` goes back to `QUEUED` with `requeue` (below), `REJECTED` back to `NEW` when
`master_cv.yaml` changes or with `requeue <id>`, and `mark-applied` turns any job you
applied to by hand into `SUBMITTED`. `requeue <id>` also sends back to `QUEUED` a job you
reviewed (`GAP_PARTIAL`, `REVIEW_GEO`) or whose missing answers you saved in
`qa_memory.yaml` (`SKIPPED_TEXTAREAS`, `SKIPPED_LOW_CONFIDENCE`), with the same checks as a
`FAILED` one. `status` shows the counters; the reason of each
decision is stored with the job.

## Failed applications

A `FAILED` job is fixed and sent again, never dropped:

- **The resume is kept.** Each failed attempt copies the resume it used to
  `data/resumes/failed/<job>/<application>_<file>.pdf`, never over an earlier copy; when
  the copy fails, the reason of the job says so (`resume not kept: …`). A resume missing or
  unusable at pre-flight is `FAILED` as well, before any browser or e-mail (no attempt, no
  circuit-breaker failure).
- **No resume from another CV is sent.** Right before sending, a resume not compiled from the
  `master_cv.yaml` in use (its content hash, kept with the resume's tailoring notes in the job's
  audit) is compiled again, and the report shows the notes of the new one. When that fails, or
  while the daemon still runs an older configuration, the job stays `QUEUED`, left alone for the
  rest of the day or until the daemon restarts, and is never sent with the old resume. A dry run
  leaves the resume as it is.
- **`status` lists them** with their reason and how many times they were requeued.
- **`requeue <id>...` sends them again** once the cause is fixed. It checks a `FAILED`
  job again against the current `profile_rules.yaml` and negative gate —
  every rule but the age, since a fix may take days; a job they refuse becomes
  `SKIPPED_RULES` with the reason. A missing or unusable resume is compiled again. The job
  goes back to `QUEUED` and the daemon applies with the usual pace, daily cap, circuit
  breaker and pre-flight checks (all but the age, again).
- **A new build requeues them by itself.** The first time a new `bin/job-engine` starts
  the apply daemon (size and modification time of the binary, kept in the database), it
  runs `requeue --failed`: at most 3 requeues per job, after which the job stays `FAILED`
  in `status` until `requeue <id>`.
- **Unconfirmed failures wait for you.** A failure after the submit click
  (`unconfirmed after submit: …`: no confirmation on the page, or none after the security
  code) may have reached the company, so neither `--failed` nor the daemon touches it:
  check the mailbox or the ATS, then `requeue <id>` if the application did not arrive.

## New skills and applications made by hand

A job rejected for a skill the CV lacked gets another chance once the skill is in
`master_cv.yaml`:

- **A new `master_cv.yaml` reevaluates the rejected jobs by itself.** The first match after
  the file's content changes (SHA-256, kept in the database; the cycle restarts by itself
  when the file changes) sends back to matching (`NEW`) every job `REJECTED` by the
  negative gate or the coverage, after checking it again against `profile_rules.yaml` —
  every rule but the age; a job they refuse becomes `SKIPPED_RULES`. The match then runs
  the whole funnel: a job still below the coverage stays `REJECTED` with the new reason,
  one that passes is audited and gets its resume, and the queue takes it within the daily
  capacity. Like requeued `FAILED` jobs, these are matched and applied to whatever their
  age. Each return to matching counts as a reopen, apart from the `FAILED` requeues: the
  circuit breaker and the limit of 3 requeues still only see `FAILED` jobs. A batch cut
  short, or a job the database refused, runs again at the next match.
- **The auditor's rejections stay.** `requeue <id>` sends any `REJECTED` job back to
  matching, whoever rejected it.
- **Jobs without an automatic channel** (a job board page and no e-mail, e.g. Himalayas)
  become `SKIPPED_DOMAIN` even when they match: apply by hand, then
  `mark-applied <id>...`. Each job becomes `SUBMITTED` with an application on the `manual`
  channel: `status` lists it, and the 120-day company cooldown keeps the engine away from
  the company's other jobs. The daily cap only counts the engine's own applications. A
  `QUEUED` job leaves the queue — mark it before you apply to it by hand, so the daemon
  does not take it meanwhile; `SUBMITTED` and `CONFIRMED` jobs are refused.

## Troubleshooting

- **`onboard` lists ✗ items** — fix them and run it again; it is idempotent.
- **"Ollama not reachable"** — `brew services start ollama`; `ollama list` must show both models.
- **Nothing gets queued** — `status` → sources and counters. The freshness window and the
  location rules are strict by design; `match` prints how many jobs each stage removed.
- **An adapter is PAUSED** — an ATS changed its form or kept failing; check
  `data/logs/failed-*.png` and `alerts.log`, then `status --reset-breakers`.
- **A job is FAILED** — `status` shows why; fix the cause, then `./bin/job-engine requeue <id>`
  (or `make build` and let the daemon requeue it).
- **macOS keeps asking for App Management** — `make build` signs `bin/job-engine` with
  the Apple Development certificate of your keychain and the identifier
  `com.jobengine.job-engine`, so a permission granted once survives rebuilds (until the
  certificate is renewed). Without a certificate the binary is signed ad hoc and every
  build is a new app to macOS.
- **Mail errors under launchd** — environment variables from your shell are not
  inherited; use `mail.password_command` with the Keychain.

## Development

```text
cmd/job-engine/        entry point (signal-aware context)
internal/cli/          Cobra commands: onboard, sync-visa-db, collect, match, apply, requeue, mark-applied,
                       status, launchd
internal/app/          wiring of config, database and services
internal/config/       strict YAML loaders + validation (unknown keys are errors)
internal/db/           SQLite (modernc, WAL), migrations, jobs, applications, boards, visa, breakers
internal/collector/    ATS + board fetchers, Common Crawl discovery, apply-link resolution
internal/rules/        profile_rules.yaml evaluator, lingua-go language detection
internal/geo/          offline country/region/city parsing
internal/matcher/      dedup, ontology, Tversky, BM25F, RRF, auditor, pipeline
internal/llm/          Ollama client (chat, two-step JSON, embeddings, reranker)
internal/resume/       tailoring, Typst compile, pdftotext validation
internal/mail/         IMAP (codes, confirmations) and SMTP
internal/applicator/   browser, pre-flight, form engine, adapters (greenhouse.go, lever.go,
                       ashby.go, workable.go), a11y fallback, letters, runner/daemon, requeue
config/                *.example.yaml (versioned) + templates/ats_resume.typ
data/                  jobs.db, browser_profile/, resumes/, logs/ (git-ignored)
```

`make check` runs everything, including browser tests against local replicas of
the Greenhouse, Lever and Ashby forms (they use your Chrome, or `$CHROME_BIN`,
and are skipped when none is found). The binary is ~140 MB because lingua-go
embeds its language models.

## Decisions beyond the documentation

- `go.yaml.in/yaml/v3` instead of the archived `gopkg.in/yaml.v3` (same API).
- `config/engine.yaml` holds the runtime settings; every value defaults to the
  documented constant.
- A `Worldwide` remote region (English) next to Europe/Portugal/US/Brazil; remote
  jobs without any region go to the auditor's geo review.
- Kotlin / Jetpack Compose are in the example negative gate, as in §3.
- Greenhouse is fetched in two phases (list, then details of relevant titles).
- Quiet company boards are polled every 24 h; a paused adapter gets one trial
  attempt after 24 h (half-open circuit breaker).
- Invisible/passive CAPTCHAs (Lever loads hCaptcha on every form) are not
  blockers; a challenge actually shown on screen is (`SKIPPED_CAPTCHA`).
- Jobs without an e-mail or whitelisted ATS form are skipped before the LLM
  audit (`SKIPPED_DOMAIN`) so the model's time goes to jobs it can apply to.
- Himalayas is read through its search endpoint (`/jobs/api/search`, one query per
  term) instead of the full `/jobs/api` feed.
- Brazil's big-company list uses the §2.2 keys (`only_large_companies` +
  `large_company_whitelist`) rather than the `brazil_tier1_companies` name of §1.3.
- Dropdowns (React-Select / `role="combobox"`) are answered by clicking the matching
  option, typing a query only when the list is empty or long: on live Greenhouse
  forms, typing the answer + `Enter` picked the wrong option or none.
- The cross-encoder of §3 stage 4 is optional (`llm.reranker_url`); without it the
  35 finalists come from the RRF order.
- The agents keep the Mac awake on AC power (`application.keep_awake`, `caffeinate -s`)
  and hold `caffeinate -i` during each collection and application, so an unattended Mac
  keeps its schedule; on battery it sleeps as usual between runs.
- SMS/phone verification walls are `SKIPPED_CAPTCHA` (identity barrier, §7.4).
- Optional `.docx` (§5.5): when a form's resume input refuses PDF, the PDF text
  goes through `pdftotext` → `pandoc`; without pandoc the job is `SKIPPED_FORMAT`.
- `apply --dry-run` and `launchd` are additions for safe testing and the §8.2 agents.
- ESCO adds synonyms only from concepts whose preferred label is a skill the engine
  already knows ("Swift (computer programming)" → Swift). Umbrella concepts that list
  products as alternative labels ("database management systems": Sybase, PeopleSoft…;
  "ICT project management methodologies": Scrum, PRINCE2…) are ignored, and each concept
  is judged against the vocabulary as it was before loading (the ML programming language
  is not machine learning). Matching any label instead would have added 82 false
  synonyms to SQL, Git, Agile and Machine Learning.
- `master_cv.yaml` also takes `awards` and `volunteering` (role, organization, dates),
  printed as written in their own resume sections; section headings never end a page.
- Without a usable mailbox (no `mail.*`, or the Keychain password missing), the apply
  daemon still runs: direct e-mail applications and Greenhouse jobs (which may ask for
  an e-mailed security code after submit) stay queued instead of failing.
- Skill names that are also ordinary words (Foundation, Cursor, DRY) match only as
  written, so "a solid foundation" or "cursor-based pagination" are not skills.
- Common Crawl discovery treats a 404 ("No Captures found", e.g. boards.greenhouse.io,
  which now redirects to job-boards.greenhouse.io) as an empty pattern and keeps going.
- `scripts/overnight.sh` waits for the tools, the models and `config/READY`, then builds,
  checks (onboard + an apply dry run) and installs the launchd agents.
- `freshness.max_age_hours` (with `same_day_only: false`) is a window in hours for job
  boards that list postings a day late. Postings skipped by the rules are looked at
  again, with the current `profile_rules.yaml`, each time a source lists them.
- Optional title rules (`stack_rules.title_must_have_any`, `title_reject_any`,
  `title_keep_any`): a description that merely mentions iOS does not make "Senior
  Android Engineer" or "Product Manager" an iOS role.
- Common Crawl discovery that finds boards but fails on one pattern still counts as a
  run (next one after `interval_days`), so a refused pattern cannot stall every cycle.
- The apply daemon and the collect cycle restart themselves (exit → launchd KeepAlive) when
  `bin/job-engine` or a file in `config/` changes, so `make build` or a config edit needs no
  launchd command. The cycle keeps its own timer instead of launchd's `StartInterval`.
- Failed applications are fixed and sent again (`requeue`, and by itself once per new build,
  up to 3 times per job): requeued jobs are exempt from the age rules only, and failures
  after the submit click wait for a person, since the application may have arrived.
- Alerts (`alerts` in engine.yaml, on by default): an e-mail to the engine's mailbox and a
  macOS banner for each application sent, requests refused as too many (at most every 2 h
  per source), adapters paused by the circuit breaker and jobs sent to manual review. The
  engine ignores its own alerts (`[Kalico]` subjects) when reading confirmations and codes.
