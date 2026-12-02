// Command contentfix applies the reviewed live-copy corrections (see
// docs/content-migration.md). It is an explicit operator tool: it is never run
// at startup, and without --apply it only reports what it would change.
//
//	DATABASE_URL=postgres://... go run ./cmd/contentfix            # report only
//	DATABASE_URL=postgres://... go run ./cmd/contentfix --apply    # write
package main

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/joho/godotenv"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"pdfnest-backend/internal/contentfix"
)

func main() { os.Exit(run()) }

func run() int {
	apply := flag.Bool("apply", false, "write the changes (default: report only)")
	flag.Parse()

	// Variables already in the environment win over .env, so an explicit
	// DATABASE_URL always selects the target.
	_ = godotenv.Load()
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is required")
		return 2
	}
	fmt.Printf("target: %s\n", describeTarget(dsn))
	if *apply {
		fmt.Println("mode: APPLY (writes in one transaction)")
	} else {
		fmt.Println("mode: report only (no writes; pass --apply to write)")
	}

	db, err := gorm.Open(postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		fmt.Fprintln(os.Stderr, "database connection failed:", redact(err.Error(), dsn))
		return 1
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	res, err := contentfix.Run(db, contentfix.DefaultSpec(), *apply)
	if err != nil {
		fmt.Fprintln(os.Stderr, "contentfix failed, nothing was committed:", redact(err.Error(), dsn))
		return 1
	}
	for _, l := range res.Lines {
		note := ""
		if l.Note != "" {
			note = "  (" + l.Note + ")"
		}
		fmt.Printf("%-15s %-28s %-18s old=%q new=%q%s\n", l.Action, l.Table+" "+l.Key, l.Field, trunc(l.Old), trunc(l.New), note)
	}
	for _, n := range res.Notes {
		fmt.Println("note:", n)
	}
	keys := make([]string, 0, len(res.Totals))
	for k := range res.Totals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Print("totals:")
	for _, k := range keys {
		fmt.Printf(" %s=%d", k, res.Totals[k])
	}
	fmt.Println()
	return 0
}

func trunc(s string) string {
	s = contentfix.NormalizeWS(s)
	if r := []rune(s); len(r) > 60 {
		return string(r[:57]) + "..."
	}
	return s
}

// describeTarget prints host and database name only, never credentials.
func describeTarget(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		return "(unparseable DATABASE_URL)"
	}
	return fmt.Sprintf("host=%s database=%s", u.Host, strings.TrimPrefix(u.Path, "/"))
}

func redact(msg, dsn string) string {
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			msg = strings.ReplaceAll(msg, pw, "***")
		}
	}
	return msg
}
