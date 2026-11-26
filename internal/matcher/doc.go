// Package matcher ranks the postings that survive the rules engine through a
// four-stage funnel:
//
//  1. Deduplication with MinHash + LSH (Jaccard ≥ 0.80), keeping the direct
//     ATS URL or email address.
//  2. Negative gate (React Native, Flutter, ...) and the asymmetric Tversky
//     index (α = 0.1, β = 0.9) with ≥ 75% must-have coverage.
//  3. Hybrid retrieval: field-weighted BM25F plus dense embeddings, fused with
//     Reciprocal Rank Fusion (k = 60) and boosted for postings under 4h old.
//  4. Cross-encoder reranking and the LLM auditor (ALTA_ADERENCIA,
//     REVISAO_MANUAL_GEO, GAP_PARCIAL, REJEITADA).
package matcher
