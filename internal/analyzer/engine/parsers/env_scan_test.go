package parsers

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pdfnest-backend/internal/analyzer/engine"
)

// byName reduces observations to one line per name: "status|default" ("-" when none, "+" when hidden).
func summarize(obs []envObs) map[string]string {
	out := map[string]string{}
	for _, o := range obs {
		d := "-"
		if o.hasDef {
			d = o.def
		} else if o.hasDefault {
			d = "+"
		}
		out[o.name] = o.status + "|" + d
	}
	return out
}

func TestScanJSEnv(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want map[string]string
	}{
		{"bare dot read is unknown", `const a = process.env.FOO;`, map[string]string{"FOO": "unknown|-"}},
		{"bare bracket read is unknown", `const a = process.env["BAR_BAZ"];`, map[string]string{"BAR_BAZ": "unknown|-"}},
		{"or default", `const p = process.env.PORT || 3000;`, map[string]string{"PORT": "optional|3000"}},
		{"nullish string default", `const h = process.env.HOST ?? "0.0.0.0";`, map[string]string{"HOST": "optional|0.0.0.0"}},
		{"non-literal default hides value", `const h = process.env.A || process.env.B;`, map[string]string{"A": "optional|+", "B": "unknown|-"}},
		{"non-null assertion", `const k = process.env.KEY!;`, map[string]string{"KEY": "required|-"}},
		{"if guard", "if (process.env.DEBUG) { x() }", map[string]string{"DEBUG": "optional|-"}},
		{"comparison flag", `const on = process.env.FLAG === "1";`, map[string]string{"FLAG": "optional|-"}},
		{"negated guard that throws", "if (!process.env.TOKEN_URL) { throw new Error('x') }", map[string]string{"TOKEN_URL": "required|-"}},
		{"negated guard without exit", "const x = !process.env.MAYBE;", map[string]string{"MAYBE": "unknown|-"}},
		{"assigned then checked is not tracked", "const t = process.env.STRICT_T;\nif (!t) { throw new Error('x') }", map[string]string{"STRICT_T": "unknown|-"}},
		{"passed to a function is unknown", `const e = resolve(initial ?? process.env.ENGINE);`, map[string]string{"ENGINE": "unknown|-"}},
		{"arrow returns the read", `const r = { A: () => process.env.NEXT_PUBLIC_FLAG_A };`, map[string]string{"NEXT_PUBLIC_FLAG_A": "unknown|-"}},
		{"empty default is not a default", `const r = process.env.EMPTYD || "";`, map[string]string{"EMPTYD": "optional|"}},
		{"import.meta.env bare read", `const u = import.meta.env.VITE_API;`, map[string]string{"VITE_API": "unknown|-"}},
		{"next public", `fetch(process.env.NEXT_PUBLIC_API_URL + "/x")`, map[string]string{"NEXT_PUBLIC_API_URL": "unknown|-"}},
		{"template literal expression", "const u = `${process.env.NEXT_PUBLIC_BASE}/v1`;", map[string]string{"NEXT_PUBLIC_BASE": "unknown|-"}},
		{"destructuring", `const { A, B = "x", C: renamed } = process.env;`, map[string]string{"A": "unknown|-", "B": "optional|x", "C": "unknown|-"}},
		// negatives
		{"comment line", "// uses process.env.NOPE here", map[string]string{}},
		{"block comment", "/* process.env.NOPE */ const a = 1;", map[string]string{}},
		{"string literal", `const s = "process.env.NOPE";`, map[string]string{}},
		{"single-quoted string", `const s = 'read process.env.NOPE';`, map[string]string{}},
		{"template text", "const s = `process.env.NOPE`;", map[string]string{}},
		{"dynamic key", `const v = process.env[name];`, map[string]string{}},
		{"assignment is a write", `process.env.WRITTEN = "x";`, map[string]string{}},
		{"bare process.env", `const e = process.env;`, map[string]string{}},
		{"other object", `const v = config.process.env.NOPE;`, map[string]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, summarize(scanJSEnv("a.ts", []byte(tc.src))))
		})
	}
}

func TestScanPythonEnv(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want map[string]string
	}{
		{"environ index is strict", `x = os.environ["DB_URL"]`, map[string]string{"DB_URL": "required|-"}},
		{"strict: guard exits", "tok = os.getenv(\"STRICT_P\")\nif tok is None:\n    sys.exit(1)\n", map[string]string{"STRICT_P": "required|-"}},
		{"bare get is unknown", `x = os.getenv("BARE_P")`, map[string]string{"BARE_P": "unknown|-"}},
		{"environ get default", `x = os.environ.get("MODE", "dev")`, map[string]string{"MODE": "optional|dev"}},
		{"getenv default int", `x = os.getenv("WORKERS", 4)`, map[string]string{"WORKERS": "optional|4"}},
		{"getenv keyword free default expr", `x = os.getenv("A", compute())`, map[string]string{"A": "optional|+"}},
		{"get without default unknown", `x = os.environ.get("MAYBE")`, map[string]string{"MAYBE": "unknown|-"}},
		{"get none default", `x = os.environ.get("MAYBE", None)`, map[string]string{"MAYBE": "unknown|-"}},
		{"or default", `x = os.getenv("LVL") or "info"`, map[string]string{"LVL": "optional|info"}},
		{"guard raises", "tok = os.getenv(\"TOK_URL\")\nif not tok:\n    raise RuntimeError('x')\n", map[string]string{"TOK_URL": "required|-"}},
		{"guard presence", "v = os.getenv(\"OPT\")\nif v:\n    use(v)\n", map[string]string{"OPT": "optional|-"}},
		{"is not none guard", "v = os.getenv(\"OPT2\")\nif v is not None:\n    use(v)\n", map[string]string{"OPT2": "optional|-"}},
		{"setdefault", `os.environ.setdefault("TZ", "UTC")`, map[string]string{"TZ": "optional|UTC"}},
		{"in environ", `if "FEATURE" in os.environ: pass`, map[string]string{"FEATURE": "optional|-"}},
		{"f-string expression", "msg = f\"{os.environ['HOME_DIR']}/x\"", map[string]string{"HOME_DIR": "required|-"}},
		{"from os import", "from os import environ, getenv\na = environ[\"E1\"]\nb = getenv(\"E2\", \"d\")\n", map[string]string{"E1": "required|-", "E2": "optional|d"}},
		{"decouple", "from decouple import config\nx = config(\"SECRET_URL\")\ny = config(\"DEBUG_MODE\", default=False)\n", map[string]string{"SECRET_URL": "required|-", "DEBUG_MODE": "optional|false"}},
		{"django environ", "import environ\nenv = environ.Env()\nx = env(\"D1\")\ny = env.int(\"D2\", default=5)\n", map[string]string{"D1": "required|-", "D2": "optional|5"}},
		// negatives
		{"comment", "# os.environ[\"NOPE\"]\n", map[string]string{}},
		{"string", `x = "os.environ['NOPE']"`, map[string]string{}},
		{"docstring", "def f():\n    \"\"\"os.getenv('NOPE')\"\"\"\n", map[string]string{}},
		{"dynamic key", `x = os.environ[key]`, map[string]string{}},
		{"dynamic get", `x = os.environ.get(name, "d")`, map[string]string{}},
		{"assignment write", `os.environ["WRITTEN"] = "x"`, map[string]string{}},
		{"delete", `del os.environ["GONE"]`, map[string]string{}},
		{"config without decouple import", `x = config("NOPE")`, map[string]string{}},
		{"other receiver", `x = cache.get("NOPE")`, map[string]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, summarize(scanPythonEnv("a.py", []byte(tc.src))))
		})
	}
}

func TestScanPythonSettingsClass(t *testing.T) {
	src := `from pydantic_settings import BaseSettings, SettingsConfigDict
from pydantic import Field

class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_prefix="APP_")
    redis_url: str
    log_level: str = "info"
    timeout: int = Field(30)
    token_url: str = Field(...)
    other: str = Field(default_factory=make, alias="ALIASED")
    _private: str = "x"
    helper_count: ClassVar[int] = 1

    def method(self):
        return os.getenv("INSIDE")

class NotSettings:
    ignored: str = "x"
`
	got := summarize(scanPythonEnv("settings.py", []byte(src)))
	assert.Equal(t, map[string]string{
		"APP_REDIS_URL": "required|-",
		"APP_LOG_LEVEL": "optional|info",
		"APP_TIMEOUT":   "optional|30",
		"APP_TOKEN_URL": "required|-",
		"ALIASED":       "optional|+",
		"INSIDE":        "unknown|-",
	}, got)
}

func TestScanPythonSettingsLegacyConfigClass(t *testing.T) {
	src := "class S(BaseSettings):\n    db_host: str = \"localhost\"\n\n    class Config:\n        env_prefix = \"SVC_\"\n"
	assert.Equal(t, map[string]string{"SVC_DB_HOST": "optional|localhost"}, summarize(scanPythonEnv("s.py", []byte(src))))
}

func goObs(t *testing.T, src string) map[string]string {
	t.Helper()
	return summarize(scanGoEnv([]goSource{{rel: "main.go", src: []byte(src)}}))
}

func TestScanGoEnv(t *testing.T) {
	pre := "package main\nimport (\"os\"; \"strings\"; \"log\"; \"cmp\"; \"fmt\"; \"errors\")\nvar _ = strings.TrimSpace\nvar _ = log.Println\nvar _ = cmp.Or[string]\nvar _ = fmt.Sprint\nvar _ = errors.New\n"
	cases := []struct {
		name string
		body string
		want map[string]string
	}{
		{"bare getenv is unknown", `func f() { dsn := os.Getenv("DSN"); use(dsn) }`, map[string]string{"DSN": "unknown|-"}},
		{"empty check with default", `func f() { p := os.Getenv("PORT"); if p == "" { p = "8080" }; use(p) }`, map[string]string{"PORT": "optional|8080"}},
		{"empty check fatal", `func f() { s := os.Getenv("JWT_URL"); if s == "" { log.Fatal("x") }; use(s) }`, map[string]string{"JWT_URL": "required|-"}},
		{"bare assign is unknown", `func f() { dsn := os.Getenv("BARE_GO"); use(dsn) }`, map[string]string{"BARE_GO": "unknown|-"}},
		{"bare var decl is unknown", `func f() { var v = os.Getenv("BARE_VAR"); use(v) }`, map[string]string{"BARE_VAR": "unknown|-"}},
		{"strict: explicit error return on missing", `func f() error { v := os.Getenv("STRICT_G"); if v == "" { return fmt.Errorf("missing") }; use(v); return nil }`, map[string]string{"STRICT_G": "required|-"}},
		{"empty check returns error", `func f() error { s := os.Getenv("DB_URL"); if s == "" { return errors.New("x") }; use(s); return nil }`, map[string]string{"DB_URL": "required|-"}},
		{"empty check plain return is optional", `func f() { s := os.Getenv("REDIS_HOST"); if s == "" { return }; use(s) }`, map[string]string{"REDIS_HOST": "optional|-"}},
		{"presence guard", `func f() { s := os.Getenv("OPT"); if s != "" { use(s) } }`, map[string]string{"OPT": "optional|-"}},
		{"trimmed read", `func f() { s := strings.TrimSpace(os.Getenv("TRIMMED")); if s == "" { s = "x" }; use(s) }`, map[string]string{"TRIMMED": "optional|x"}},
		{"len check", `func f() { s := os.Getenv("LENV"); if len(s) == 0 { s = "d" }; use(s) }`, map[string]string{"LENV": "optional|d"}},
		{"lookup ok present", `func f() { v, ok := os.LookupEnv("LK"); if ok { use(v) } }`, map[string]string{"LK": "optional|-"}},
		{"lookup not ok default", `func f() { v, ok := os.LookupEnv("LK2"); if !ok { v = "z" }; use(v) }`, map[string]string{"LK2": "optional|z"}},
		{"lookup not ok panic", `func f() { v, ok := os.LookupEnv("LK3"); if !ok { panic("x") }; use(v) }`, map[string]string{"LK3": "required|-"}},
		{"lookup unanalyzed is unknown", `func f() { v, _ := os.LookupEnv("LK4"); use(v) }`, map[string]string{"LK4": "unknown|-"}},
		{"comparison flag", `func f() bool { return os.Getenv("FLAGGED") == "1" }`, map[string]string{"FLAGGED": "optional|-"}},
		{"cmp.Or default", `func f() string { return cmp.Or(os.Getenv("ORV"), "dflt") }`, map[string]string{"ORV": "optional|dflt"}},
		{"if init present", `func f() { if v := os.Getenv("INIT"); v != "" { use(v) } }`, map[string]string{"INIT": "optional|-"}},
		{"constant name", "const EnvHost = \"HOST_NAME\"\nfunc f() { h := os.Getenv(EnvHost); use(h) }", map[string]string{"HOST_NAME": "unknown|-"}},
		{"passed to another function is unknown", `func f() { use(os.Getenv("DELEGATED")) }`, map[string]string{"DELEGATED": "unknown|-"}},
		{"flag comparison on the variable", `func f() { v := os.Getenv("SWITCHED"); if v != "false" && v != "0" { use(v) } }`, map[string]string{"SWITCHED": "optional|-"}},
		{"guard in an outer block", `func f() { dir := os.Getenv("A_DIR"); if dir == "" { dir = os.Getenv("B_DIR") }; if dir == "" { dir = join("x") }; use(dir) }`, map[string]string{"A_DIR": "optional|+", "B_DIR": "optional|+"}},
		{"helper with fallback param", "func getEnv(key, fallback string) string { if v := os.Getenv(key); v != \"\" { return v }; return fallback }\nfunc f() { use(getEnv(\"H1\", \"dv\")); use(getEnv(\"H2\", computed())) }",
			map[string]string{"H1": "optional|dv", "H2": "optional|+"}},
		{"strict helper", "func mustEnv(key string) string { v := os.Getenv(key); if v == \"\" { panic(\"missing\") }; return v }\nfunc f() { use(mustEnv(\"M1\")) }", map[string]string{"M1": "required|-"}},
		{"helper without semantics is unknown", "func raw(key string) string { return os.Getenv(key) }\nfunc f() { use(raw(\"R1\")) }", map[string]string{"R1": "unknown|-"}},
		// negatives
		{"dynamic key", `func f(k string) { use(os.Getenv(k)) }`, map[string]string{}},
		{"comment", "// os.Getenv(\"NOPE\")\nfunc f() {}", map[string]string{}},
		{"string literal", "func f() { use(\"os.Getenv(\\\"NOPE\\\")\") }", map[string]string{}},
		{"unrelated receiver", `func f() { use(env.Getenv("NOPE")) }`, map[string]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := goObs(t, pre+"func use(a ...any) {}\n"+tc.body)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestScanGoViper(t *testing.T) {
	src := `package main
import "github.com/spf13/viper"
func f() {
	viper.AutomaticEnv()
	_ = viper.BindEnv("db_url")
	_ = viper.BindEnv("token", "SVC_TOKEN_URL")
	_ = viper.GetString("LOG_LEVEL")
	_ = viper.GetString("not.an.env.key")
}`
	assert.Equal(t, map[string]string{
		"DB_URL":        "unknown|-",
		"SVC_TOKEN_URL": "unknown|-",
		"LOG_LEVEL":     "unknown|-",
	}, goObs(t, src))
}

func TestScanConfigFiles(t *testing.T) {
	compose := `services:
  api:
    image: x
    environment:
      - PORT=8080
      - PLAIN
      - DB_PASS=${DB_PASS:?must be set}
    env_file:
      - .env
  web:
    environment:
      API_URL: ${API_URL:-http://localhost:8080}
      MODE: production
# ${COMMENTED_OUT}
`
	got := summarize(scanComposeEnv("docker-compose.yml", []byte(compose)))
	assert.Equal(t, "unknown|-", got["PORT"])
	assert.Equal(t, "unknown|-", got["PLAIN"])
	assert.Equal(t, "required|-", got["DB_PASS"])
	assert.Equal(t, "optional|+", got["API_URL"])
	assert.Equal(t, "unknown|-", got["MODE"])
	assert.NotContains(t, got, "COMMENTED_OUT")

	docker := "FROM alpine\nENV APP_ENV=production LOG=1\nENV LEGACY value\nARG BUILD_ID\nARG WITH_DEFAULT=1\n"
	got = summarize(scanDockerfileEnv("Dockerfile", []byte(docker)))
	assert.Equal(t, "optional|+", got["APP_ENV"])
	assert.Equal(t, "optional|+", got["LEGACY"])
	assert.Equal(t, "unknown|-", got["BUILD_ID"])
	assert.Equal(t, "optional|+", got["WITH_DEFAULT"])

	wf := `jobs:
  build:
    env:
      NODE_ENV: test
    steps:
      - run: x
        env:
          TOKEN_FROM: ${{ secrets.DEPLOY_TOKEN }}
          GH: ${{ secrets.GITHUB_TOKEN }}
          V: ${{ vars.REGION }}
`
	obs := scanWorkflowEnv(".github/workflows/ci.yml", []byte(wf))
	got = summarize(obs)
	assert.Contains(t, got, "NODE_ENV")
	assert.Contains(t, got, "TOKEN_FROM")
	assert.Contains(t, got, "DEPLOY_TOKEN")
	assert.Contains(t, got, "REGION")
	assert.NotContains(t, got, "GITHUB_TOKEN")
	for _, o := range obs {
		assert.Equal(t, envKindCI, o.kind)
	}

	vercel := `{"env": {"A_ONE": "x"}, "build": {"env": {"B_TWO": "y"}}}`
	got = summarize(scanPlatformConfigEnv("vercel.json", "vercel.json", []byte(vercel)))
	assert.Contains(t, got, "A_ONE")
	assert.Contains(t, got, "B_TWO")

	toml := "[build]\ncommand = \"x\"\n[build.environment]\nNODE_VERSION = \"20\"\n[other]\nNOT_ENV = 1\n"
	got = summarize(scanPlatformConfigEnv("netlify.toml", "netlify.toml", []byte(toml)))
	assert.Equal(t, map[string]string{"NODE_VERSION": "unknown|-"}, got)
}

func TestConfigFilesNeverCarryValues(t *testing.T) {
	compose := "services:\n  a:\n    environment:\n      - DB_PASS=fakecompose123secretvalue\n      - URL=${U:-postgres://fakeuser:fakepass@db/x}\n"
	for _, o := range scanComposeEnv("docker-compose.yml", []byte(compose)) {
		assert.False(t, o.hasDef, o.name)
		assert.Empty(t, o.def, o.name)
	}
	docker := "ENV API_TOKEN=fakedockertoken12345\nARG PASS=fakeargvalue\n"
	for _, o := range scanDockerfileEnv("Dockerfile", []byte(docker)) {
		assert.False(t, o.hasDef)
		assert.Empty(t, o.def)
	}
}

func obsFor(name, file string, line int, kind, status string, hasDef bool, def string) envObs {
	return envObs{name: name, file: file, line: line, kind: kind, status: status, hasDefault: hasDef, def: def, hasDef: hasDef && def != ""}
}

func TestFinalizeStatusLogic(t *testing.T) {
	cases := []struct {
		name string
		obs  []envObs
		want string
	}{
		{"single required", []envObs{obsFor("A", "a.go", 1, envKindCode, envStatusRequired, false, "")}, envStatusRequired},
		{"all optional", []envObs{obsFor("A", "a.go", 1, envKindCode, envStatusOptional, true, "x"), obsFor("A", "b.go", 2, envKindCode, envStatusOptional, false, "")}, envStatusOptional},
		{"optional plus unknown code read", []envObs{obsFor("A", "a.go", 1, envKindCode, envStatusOptional, true, "x"), obsFor("A", "b.go", 2, envKindCode, envStatusUnknown, false, "")}, envStatusUnknown},
		{"conflicting sources stay unknown", []envObs{obsFor("A", "a.go", 1, envKindCode, envStatusOptional, true, "x"), obsFor("A", "b.go", 2, envKindCode, envStatusRequired, false, "")}, envStatusUnknown},
		{"several required stay required", []envObs{obsFor("A", "a.go", 1, envKindCode, envStatusRequired, false, ""), obsFor("A", "b.go", 2, envKindCode, envStatusRequired, false, "")}, envStatusRequired},
		{"template only is unknown", []envObs{obsFor("A", ".env.example", 1, envKindTemplate, envStatusUnknown, false, "")}, envStatusUnknown},
		{"template does not disturb optional", []envObs{obsFor("A", ".env.example", 1, envKindTemplate, envStatusUnknown, false, ""), obsFor("A", "a.py", 3, envKindCode, envStatusOptional, true, "x")}, envStatusOptional},
		{"empty-string fallback is unknown", []envObs{{name: "A", file: "a.py", line: 1, kind: envKindCode, status: envStatusOptional, hasDefault: true, hasDef: true, def: ""}}, envStatusUnknown},
		{"compose required", []envObs{obsFor("A", "compose.yml", 4, envKindCompose, envStatusRequired, false, "")}, envStatusRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vars, _ := finalizeEnvironment(tc.obs)
			require.Len(t, vars, 1)
			assert.Equal(t, tc.want, vars[0].Status)
			assert.Equal(t, tc.want == envStatusRequired, vars[0].Required)
		})
	}
}

func TestFinalizeDefaults(t *testing.T) {
	get := func(obs ...envObs) engine.EnvironmentVariable {
		vars, _ := finalizeEnvironment(obs)
		require.Len(t, vars, 1)
		return vars[0]
	}
	// secret-typed variable never shows a default, but hasDefault stays true
	v := get(obsFor("API_SECRET", "a.py", 1, envKindCode, envStatusOptional, true, "plain-looking"))
	assert.Nil(t, v.DefaultValue)
	assert.True(t, v.HasDefault)
	assert.Equal(t, engine.EnvVarSecret, v.InferredType)

	// URL credentials are masked in the shown default
	v = get(obsFor("DATABASE_URL", "a.go", 1, envKindCode, envStatusOptional, true, "postgres://fakeuser:fakepass@db:5432/app"))
	require.NotNil(t, v.DefaultValue)
	assert.Equal(t, "postgres://<credentials>@db:5432/app", *v.DefaultValue)
	assert.NotContains(t, *v.DefaultValue, "fakepass")

	// secret-shaped value under an innocent name is dropped
	v = get(obsFor("SETTING_X", "a.py", 1, envKindCode, envStatusOptional, true, "sk_live_abcdef1234567890abcdef"))
	assert.Nil(t, v.DefaultValue)
	assert.True(t, v.HasDefault)

	// conflicting literals show nothing
	v = get(obsFor("MODE", "a.go", 1, envKindCode, envStatusOptional, true, "a"), obsFor("MODE", "b.go", 1, envKindCode, envStatusOptional, true, "b"))
	assert.Nil(t, v.DefaultValue)

	// code default wins over a template example
	v = get(obsFor("PORT", ".env.example", 1, envKindTemplate, envStatusUnknown, false, ""), envObs{name: "PORT", file: ".env.example", line: 2, kind: envKindTemplate, status: envStatusUnknown, def: "9999", hasDef: true},
		obsFor("PORT", "a.go", 3, envKindCode, envStatusOptional, true, "8080"))
	require.NotNil(t, v.DefaultValue)
	assert.Equal(t, "8080", *v.DefaultValue)
}

func TestFinalizeMergeExposureAndEvidence(t *testing.T) {
	var obs []envObs
	for i := 1; i <= 8; i++ {
		obs = append(obs, obsFor("SHARED", fmt.Sprintf("f%d.go", i), i, envKindCode, envStatusRequired, false, ""))
	}
	obs = append(obs, obsFor("shared", "x.go", 1, envKindCode, envStatusRequired, false, "")) // case-sensitive: separate
	obs = append(obs, obsFor("NEXT_PUBLIC_X", "a.ts", 1, envKindCode, envStatusRequired, false, ""))
	obs = append(obs, obsFor("CI_ONLY", ".github/workflows/ci.yml", 3, envKindCI, envStatusUnknown, false, ""))
	obs = append(obs, obsFor("MIXED", ".github/workflows/ci.yml", 3, envKindCI, envStatusUnknown, false, ""), obsFor("MIXED", "a.go", 1, envKindCode, envStatusRequired, false, ""))
	vars, _ := finalizeEnvironment(obs)
	m := map[string]engine.EnvironmentVariable{}
	for _, v := range vars {
		m[v.Name] = v
	}
	assert.Len(t, m, 5)
	s := m["SHARED"]
	assert.Equal(t, 8, s.SourceCount)
	assert.Len(t, s.Sources, 5)
	assert.Len(t, s.References, 5)
	assert.Equal(t, "f1.go:1", s.References[0])
	assert.Equal(t, envExposureBrowser, m["NEXT_PUBLIC_X"].Exposure)
	assert.Equal(t, envExposureCI, m["CI_ONLY"].Exposure)
	assert.Equal(t, envExposureServer, m["MIXED"].Exposure)
	assert.Equal(t, envExposureServer, s.Exposure)
}

func TestFinalizeCapAddsWarning(t *testing.T) {
	var obs []envObs
	for i := 0; i < maxEnvVariables+25; i++ {
		obs = append(obs, obsFor(fmt.Sprintf("VAR_%04d", i), "a.go", i+1, envKindCode, envStatusRequired, false, ""))
	}
	vars, warnings := finalizeEnvironment(obs)
	assert.Len(t, vars, maxEnvVariables)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "25 variable(s) were left out")
	assert.NotContains(t, warnings[0], "VAR_")
	assert.True(t, sort.SliceIsSorted(vars, func(i, j int) bool { return vars[i].Name < vars[j].Name }))
}

func TestGenerateEnvExample(t *testing.T) {
	def := "8080"
	masked := "postgres://<credentials>@db/app"
	vars := []engine.EnvironmentVariable{
		{Name: "API_TOKEN", InferredType: engine.EnvVarSecret, Status: envStatusRequired, Exposure: envExposureServer},
		{Name: "API_PORT", InferredType: engine.EnvVarNumber, Status: envStatusOptional, DefaultValue: &def, Exposure: envExposureServer},
		{Name: "DATABASE_URL", InferredType: engine.EnvVarURL, Status: envStatusRequired, DefaultValue: &masked, Exposure: envExposureServer},
		{Name: "NEXT_PUBLIC_API_URL", InferredType: engine.EnvVarURL, Status: envStatusRequired, Exposure: envExposureBrowser},
		{Name: "NEXT_PUBLIC_MODE", InferredType: engine.EnvVarString, Status: envStatusUnknown, Exposure: envExposureBrowser},
	}
	out := GenerateEnvExample(vars)
	assert.Contains(t, out, "API_TOKEN=<set-me>")
	assert.NotContains(t, out, "changeme")
	assert.Contains(t, out, "API_PORT=8080")
	assert.Contains(t, out, "DATABASE_URL=<your-database-url>")
	assert.NotContains(t, out, "<credentials>")
	assert.Contains(t, out, "# required; exposed to the browser\nNEXT_PUBLIC_API_URL=")
	assert.Contains(t, out, "# optional\nAPI_PORT=8080")
	assert.Contains(t, out, "# exposed to the browser\nNEXT_PUBLIC_MODE=") // unknown status carries no label
	assert.NotContains(t, out, "unknown")
	assert.Contains(t, out, "# ---- API ----")
	assert.Contains(t, out, "# ---- NEXT ----")
	assert.True(t, strings.HasSuffix(out, "\n"))
	assert.Equal(t, "", GenerateEnvExample(nil))
}
