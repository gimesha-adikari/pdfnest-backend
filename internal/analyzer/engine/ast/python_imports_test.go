package ast

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pyImports(t *testing.T, src string) []ImportItem {
	t.Helper()
	res, err := parsePythonFile(context.Background(), "pkg/mod.py", []byte(src), nil)
	require.NoError(t, err)
	return res.Imports
}

func paths(items []ImportItem) []string {
	out := make([]string, 0, len(items))
	for _, i := range items {
		out = append(out, i.ImportPath)
	}
	return out
}

func TestParsePythonImportForms(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"plain import", "import os\n", []string{"os"}},
		{"dotted import", "import a.b.c\n", []string{"a.b.c"}},
		{"import with alias", "import a.b as z\n", []string{"a.b"}},
		{"import list", "import os, sys as s, a.b\n", []string{"os", "sys", "a.b"}},
		{"from import", "from x.y import a\n", []string{"x.y", "x.y.a"}},
		{"from import list with alias", "from x import a as b, c\n", []string{"x", "x.a", "x.c"}},
		{"from import star", "from x import *\n", []string{"x"}},
		{"relative dot", "from . import y\n", []string{".", ".y"}},
		{"relative parent package", "from ..pkg import y\n", []string{"..pkg", "..pkg.y"}},
		{"relative with module", "from .sibling import Thing\n", []string{".sibling", ".sibling.Thing"}},
		{"parenthesized multi-line", "from x import (\n    a,\n    b as c,\n)\n", []string{"x", "x.a", "x.b"}},
		{"backslash continuation", "from x import a, \\\n    b\n", []string{"x", "x.a", "x.b"}},
		{"semicolon statements", "import os; import sys\n", []string{"os", "sys"}},
		{"indented import in function", "def f():\n    import json\n", []string{"json"}},
		{"trailing comment", "import os  # import fake\n", []string{"os"}},
		{"if type checking block", "if TYPE_CHECKING:\n    from .models import User\n", []string{".models", ".models.User"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, paths(pyImports(t, tc.src)))
		})
	}
}

func TestParsePythonImportNegatives(t *testing.T) {
	tests := map[string]string{
		"import in comment":            "# import secret\n",
		"import in string":             "x = 'import secret'\n",
		"import in double string":      "x = \"from a import b\"\n",
		"import in docstring":          "\"\"\"\nimport secret\nfrom a import b\n\"\"\"\n",
		"import in single docstring":   "'''\nimport secret\n'''\n",
		"from keyword in prose":        "# see from here to there\ntext = 'sent from home'\n",
		"yield from":                   "def g():\n    yield from other()\n",
		"raise from":                   "raise ValueError('x') from err\n",
		"multi-line raise from":        "raise ValueError(\n    'x'\n) from err\n",
		"importlib call":               "m = importlib.import_module('x')\n",
		"dunder import":                "m = __import__('x')\n",
		"identifier containing import": "important = 1\n",
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Empty(t, pyImports(t, src))
		})
	}
}

func TestParsePythonLineNumbersAndAfterDocstring(t *testing.T) {
	src := "\"\"\"doc\nimport nope\n\"\"\"\nimport real\n\nfrom x import (\n a,\n b)\n"
	items := pyImports(t, src)
	require.Len(t, items, 4)
	assert.Equal(t, "real", items[0].ImportPath)
	assert.Equal(t, 4, items[0].LineNumber)
	assert.Equal(t, 6, items[1].LineNumber) // statement starts at the "from" line
}

func TestParsePythonFileUsesNoNetworkOrWorker(t *testing.T) {
	// parsePythonFile is pure: it works with a cancelled-free context and no client configured.
	res, err := parsePythonFile(context.Background(), "a.py", []byte("import os\n"), nil)
	require.NoError(t, err)
	assert.Len(t, res.Imports, 1)
}
