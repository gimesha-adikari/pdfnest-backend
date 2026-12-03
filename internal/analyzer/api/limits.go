package api

import (
	"time"

	"pdfnest-backend/config"
)

// MaxUploadArchiveBytes is the largest ZIP the analyzer upload accepts. It equals the
// server-wide request body limit, because the server rejects larger bodies before this
// route runs (multipart framing means the usable file size is marginally smaller).
const MaxUploadArchiveBytes = int64(config.MaxRequestBodyBytes)

// MaxUploadArchiveMB is MaxUploadArchiveBytes in whole megabytes for user-facing messages.
const MaxUploadArchiveMB = MaxUploadArchiveBytes / (1024 * 1024)

// ArchiveRetention is how long an uploaded repository archive is kept after its last
// use. It matches the 24 h analysis progress retention, so scoping and re-analysis keep
// working for as long as the session's progress is visible. Each analysis or scope
// update on a session extends the archive's life.
const ArchiveRetention = 24 * time.Hour

// ArchiveSweepInterval is how often expired archives are collected.
const ArchiveSweepInterval = 15 * time.Minute

// archiveSweepBatch bounds the objects processed per sweep.
const archiveSweepBatch = 100
