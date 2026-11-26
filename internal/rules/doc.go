// Package rules evaluates profile_rules.yaml against a posting before any
// expensive work happens (matching, LLM calls, browser sessions):
//
//   - freshness: same-day postings only, with a priority boost under 4h;
//   - on-site/hybrid: Curitiba, or San Francisco only when the employer has
//     H-1B history (USCIS data) or the description mentions sponsorship;
//   - remote: Europe in English, Portugal (pt/en), United States without
//     blocking terms, Brazil only for large companies;
//   - language: offline detection with lingua-go.
package rules
