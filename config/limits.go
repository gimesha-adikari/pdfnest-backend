package config

// MaxRequestBodyBytes is the global HTTP request body limit enforced by the Fiber
// server. It is the single source of truth for the largest request any upload route
// can receive; per-route limits (for example the Repository Analyzer ZIP upload)
// must not exceed it because the server rejects larger bodies before handlers run.
const MaxRequestBodyBytes = 100 * 1024 * 1024
