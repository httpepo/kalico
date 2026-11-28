// Package config loads and validates the user-editable files in config/:
//
//   - master_cv.yaml: the immutable single source of truth about the
//     candidate. The engine never writes to it; the LLM may only select and
//     reorder content that already exists there.
//   - profile_rules.yaml: dynamic filtering rules (freshness, on-site and
//     remote geography, language, visa sponsorship, company size, stack).
//   - qa_memory.yaml: deterministic answers to standard ATS knockout
//     questions, used before any LLM call.
//   - engine.yaml: runtime settings (paths, sources and company slugs, Ollama,
//     mailbox, browser) and the tunable constants of the matching funnel and
//     the applicator, all defaulting to the values in the documentation.
package config
