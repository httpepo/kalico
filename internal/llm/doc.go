// Package llm is the REST client for the local Ollama server
// (http://localhost:11434). It provides embeddings (qwen3-embedding:0.6b or
// bge-m3) and the two-step auditor/Q&A pattern: the model first reasons in
// free text, then a second call at temperature 0 turns that analysis into
// strict JSON decoded into Go structs. Every technology the model cites is
// checked deterministically against master_cv.yaml before it is trusted.
package llm
