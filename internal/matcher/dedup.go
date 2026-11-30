package matcher

import (
	"context"
	"hash/fnv"
	"sort"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// MinHash/LSH parameters: 128 hash functions in 16 bands of 8 rows put the
// LSH threshold near Jaccard 0.71; candidates are then verified against the
// configured threshold (0.80 by default).
const (
	numHashes = 128
	numBands  = 16
	bandRows  = numHashes / numBands
)

var hashSeeds = func() [numHashes]uint64 {
	var s [numHashes]uint64
	x := uint64(0x9E3779B97F4A7C15)
	for i := range s {
		x = splitmix(x)
		s[i] = x
	}
	return s
}()

func splitmix(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

// Signature is a MinHash signature.
type Signature [numHashes]uint64

// shingles hashes the word 3-grams of the posting text.
func shingles(text string) map[uint64]bool {
	words := textutil.Words(text)
	if len(words) > 600 {
		words = words[:600]
	}
	out := map[uint64]bool{}
	if len(words) < 3 {
		h := fnv.New64a()
		h.Write([]byte(strings.Join(words, " ")))
		out[h.Sum64()] = true
		return out
	}
	for i := 0; i+3 <= len(words); i++ {
		h := fnv.New64a()
		h.Write([]byte(words[i] + " " + words[i+1] + " " + words[i+2]))
		out[h.Sum64()] = true
	}
	return out
}

// MinHash computes the signature of a text.
func MinHash(text string) Signature {
	var sig Signature
	for i := range sig {
		sig[i] = ^uint64(0)
	}
	for sh := range shingles(text) {
		for i, seed := range hashSeeds {
			if v := splitmix(sh ^ seed); v < sig[i] {
				sig[i] = v
			}
		}
	}
	return sig
}

// Similarity estimates the Jaccard similarity of two signatures.
func Similarity(a, b Signature) float64 {
	eq := 0
	for i := range a {
		if a[i] == b[i] {
			eq++
		}
	}
	return float64(eq) / numHashes
}

func dedupText(j *job.Job) string {
	return j.Title + " " + j.Company + " " + j.Requirements + " " + j.Description
}

// DuplicateGroups clusters jobs whose MinHash similarity reaches threshold
// (LSH banding finds candidate pairs) or that share company and normalized
// title (boards often truncate descriptions). Each group has >= 2 jobs.
func DuplicateGroups(jobs []*job.Job, threshold float64) [][]*job.Job {
	n := len(jobs)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	union := func(a, b int) { parent[find(a)] = find(b) }

	sigs := make([]Signature, n)
	buckets := map[uint64][]int{}
	titles := map[string]int{}
	for i, j := range jobs {
		sigs[i] = MinHash(dedupText(j))
		for b := 0; b < numBands; b++ {
			h := fnv.New64a()
			var buf [8]byte
			buf[0] = byte(b)
			h.Write(buf[:1])
			for r := 0; r < bandRows; r++ {
				v := sigs[i][b*bandRows+r]
				for k := 0; k < 8; k++ {
					buf[k] = byte(v >> (8 * k))
				}
				h.Write(buf[:])
			}
			key := h.Sum64()
			buckets[key] = append(buckets[key], i)
		}
		if key := job.CompanyKey(j.Company) + "|" + textutil.Normalize(j.Title); j.Company != "" {
			if other, ok := titles[key]; ok {
				union(i, other)
			} else {
				titles[key] = i
			}
		}
	}
	for _, members := range buckets {
		for x := 0; x < len(members); x++ {
			for y := x + 1; y < len(members); y++ {
				a, b := members[x], members[y]
				if find(a) != find(b) && Similarity(sigs[a], sigs[b]) >= threshold {
					union(a, b)
				}
			}
		}
	}
	groups := map[int][]*job.Job{}
	for i := range jobs {
		r := find(i)
		groups[r] = append(groups[r], jobs[i])
	}
	var out [][]*job.Job
	for _, g := range groups {
		if len(g) > 1 {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0].ID < out[j][0].ID })
	return out
}

const (
	rankPipeline = 1000
	rankATSCopy  = 100
	rankAccepted = 50
	rankNew      = 10
	rankChannel  = 1
)

// canonicalRank orders group members: jobs already in the application
// pipeline first, then the copies collected from the employer's own ATS
// (their date and rules decision are the reference: job boards re-date
// postings and some forbid replacing their link), then the copies the rules
// accept (a role posted in London and Paris keeps the allowed city), then NEW,
// then a direct application channel (documentation §3, stage 1).
func canonicalRank(j *job.Job) int {
	rank := 0
	switch j.Status {
	case job.StatusQueued, job.StatusSubmitted, job.StatusConfirmed:
		rank += rankPipeline
	case job.StatusNew:
		rank += rankNew
	}
	if j.Status != job.StatusSkippedRules {
		rank += rankAccepted
	}
	if j.ATS != "" && j.Source == j.ATS {
		rank += rankATSCopy
	}
	if ch, _, _ := job.ApplyChannel(j); ch != "" {
		rank += rankChannel
	}
	return rank
}

// Dedup merges duplicates among jobs first seen within the window, keeping
// the newest posting among equals. Jobs skipped by the rules keep their
// decision, so the collector can reopen them when the rules change.
func Dedup(ctx context.Context, store *db.Store, window time.Duration, threshold float64) (int, error) {
	jobs, err := store.JobsSeenSince(ctx, store.Now().Add(-window))
	if err != nil {
		return 0, err
	}
	merged := 0
	for _, g := range DuplicateGroups(jobs, threshold) {
		sort.SliceStable(g, func(a, b int) bool {
			ra, rb := canonicalRank(g[a]), canonicalRank(g[b])
			if ra != rb {
				return ra > rb
			}
			return g[a].EffectivePublishedAt().After(g[b].EffectivePublishedAt())
		})
		for _, dup := range g[1:] {
			if dup.Status == job.StatusSkippedRules {
				continue
			}
			if err := store.MarkDuplicate(ctx, dup, g[0]); err != nil {
				return merged, err
			}
			merged++
		}
	}
	return merged, nil
}
