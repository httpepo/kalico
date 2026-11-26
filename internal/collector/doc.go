// Package collector fetches job postings concurrently from public, read-only
// endpoints — never by scraping closed platforms such as LinkedIn or Indeed:
//
//   - ATS boards: Greenhouse, Lever, Ashby, Workable, SmartRecruiters,
//     Recruitee, Personio and Teamtailor.
//   - Remote boards: Himalayas, RemoteOK, Jobicy, Arbeitnow, Working Nomads,
//     We Work Remotely, Remotive and Hacker News "Who is hiring?".
//
// Every source has its own rate limit, and company slugs are discovered via
// the Common Crawl index. Publication time comes from the source when it is
// precise enough, falling back to the first time the posting was seen.
package collector
