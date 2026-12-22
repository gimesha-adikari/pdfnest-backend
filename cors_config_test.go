package main

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
)

func preflight(t *testing.T, app *fiber.App, origin string) map[string]string {
	t.Helper()
	req := httptest.NewRequest(fiber.MethodOptions, "/api/tasks/example", nil)
	req.Header.Set(fiber.HeaderOrigin, origin)
	req.Header.Set(fiber.HeaderAccessControlRequestMethod, fiber.MethodPost)
	req.Header.Set(fiber.HeaderAccessControlRequestHeaders, "content-type,idempotency-key")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("preflight request failed: %v", err)
	}
	defer resp.Body.Close()
	return map[string]string{
		"origin":      resp.Header.Get(fiber.HeaderAccessControlAllowOrigin),
		"credentials": resp.Header.Get(fiber.HeaderAccessControlAllowCredentials),
		"maxAge":      resp.Header.Get(fiber.HeaderAccessControlMaxAge),
	}
}

func newCORSApp() *fiber.App {
	app := fiber.New()
	app.Use(cors.New(corsConfig("https://platenpdf.com")))
	app.Post("/api/tasks/example", func(c *fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	return app
}

// Every non-simple browser request is preceded by a preflight. Without a
// max-age the browser repeats it for each request, adding a full round trip.
func TestCORSPreflightIsCacheableForTwoHours(t *testing.T) {
	got := preflight(t, newCORSApp(), "https://platenpdf.com")

	if got["maxAge"] != "7200" {
		t.Fatalf("Access-Control-Max-Age = %q, want %q", got["maxAge"], "7200")
	}
	if got["origin"] != "https://platenpdf.com" || got["credentials"] != "true" {
		t.Fatalf("allowed origin preflight = %+v, want the origin echoed with credentials", got)
	}
}

func TestCORSPreflightStillRejectsUnlistedOrigins(t *testing.T) {
	got := preflight(t, newCORSApp(), "https://evil.example")

	if got["origin"] != "" {
		t.Fatalf("Access-Control-Allow-Origin = %q for an unlisted origin, want none", got["origin"])
	}
}
