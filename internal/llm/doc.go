// Package llm is the REST client for the local oMLX server
// (http://127.0.0.1:8000), through the OpenAI API it serves: chat
// completions, embeddings (Qwen3-Embedding) and optional reranking. It
// provides the two-step auditor/Q&A pattern: the model first reasons in free
// text, then a second call at temperature 0 turns that analysis into JSON
// that oMLX holds to a schema, decoded into Go structs. Every technology the
// model cites is checked deterministically against master_cv.yaml before it
// is trusted.
package llm
