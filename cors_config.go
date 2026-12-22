package main

import "github.com/gofiber/fiber/v2/middleware/cors"

// corsPreflightMaxAge lets browsers reuse a preflight for two hours, which is
// Chromium's cap, instead of repeating it before every non-simple request.
const corsPreflightMaxAge = 2 * 60 * 60

// corsConfig is the browser CORS policy for the public API.
func corsConfig(allowedOrigins string) cors.Config {
	return cors.Config{
		AllowOrigins:     allowedOrigins,
		AllowHeaders:     "Origin, Content-Type, Accept, Authorization, X-Platen-Fingerprint,Idempotency-Key,X-Request-ID",
		AllowMethods:     "GET, POST, PUT, PATCH, DELETE, OPTIONS",
		AllowCredentials: true,
		MaxAge:           corsPreflightMaxAge,
	}
}
