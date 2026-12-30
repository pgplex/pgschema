package postgres

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestSplitDollarQuotedSegments(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		expected []dollarQuotedSegment
	}{
		{
			name:     "no dollar quotes",
			sql:      "SELECT 1 FROM public.users;",
			expected: []dollarQuotedSegment{{text: "SELECT 1 FROM public.users;", quoted: false}},
		},
		{
			name: "simple dollar-quoted body",
			sql:  "CREATE FUNCTION f() AS $$body$$ LANGUAGE sql;",
			expected: []dollarQuotedSegment{
				{text: "CREATE FUNCTION f() AS ", quoted: false},
				{text: "$$body$$", quoted: true},
				{text: " LANGUAGE sql;", quoted: false},
			},
		},
		{
			name: "named dollar-quote tag",
			sql:  "AS $func$body$func$ LANGUAGE sql;",
			expected: []dollarQuotedSegment{
				{text: "AS ", quoted: false},
				{text: "$func$body$func$", quoted: true},
				{text: " LANGUAGE sql;", quoted: false},
			},
		},
		{
			name: "parameter references not treated as dollar quotes",
			sql:  "SELECT $1 + $2 FROM t;",
			expected: []dollarQuotedSegment{
				{text: "SELECT $1 + $2 FROM t;", quoted: false},
			},
		},
		{
			name: "multiple dollar-quoted blocks",
			sql:  "AS $$body1$$; AS $f$body2$f$;",
			expected: []dollarQuotedSegment{
				{text: "AS ", quoted: false},
				{text: "$$body1$$", quoted: true},
				{text: "; AS ", quoted: false},
				{text: "$f$body2$f$", quoted: true},
				{text: ";", quoted: false},
			},
		},
		{
			name: "unterminated dollar quote",
			sql:  "AS $$body without end",
			expected: []dollarQuotedSegment{
				{text: "AS ", quoted: false},
				{text: "$$body without end", quoted: true},
			},
		},
		{
			name:     "empty input",
			sql:      "",
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := splitDollarQuotedSegments(tt.sql)
			if !reflect.DeepEqual(result, tt.expected) {
				t.Errorf("splitDollarQuotedSegments(%q)\n  got:  %+v\n  want: %+v", tt.sql, result, tt.expected)
			}
		})
	}
}

// A dollar-quote tag only opens a dollar-quoted block in code. Inside a string
// literal, a quoted identifier or a comment it is ordinary text.
func TestSplitDollarQuotedSegments_TagsOutsideCode(t *testing.T) {
	unquoted := func(text string) []dollarQuotedSegment {
		return []dollarQuotedSegment{{text: text, quoted: false}}
	}
	tests := []struct {
		name     string
		sql      string
		segments []dollarQuotedSegment // nil: the whole input is one unquoted segment
		stripped string                // stripSchemaQualifications(sql, "public")
	}{
		{
			name:     "$$ inside two string literals",
			sql:      "INSERT INTO t VALUES ('a $$ b'); INSERT INTO t VALUES ('c $$ public.x d'); SELECT public.fn();",
			stripped: "INSERT INTO t VALUES ('a $$ b'); INSERT INTO t VALUES ('c $$ public.x d'); SELECT fn();",
		},
		{
			name:     "$$ and $$$ as whole string literals",
			sql:      "INSERT INTO r VALUES (1,'$$'); INSERT INTO public.r VALUES (2,'$$$');",
			stripped: "INSERT INTO r VALUES (1,'$$'); INSERT INTO r VALUES (2,'$$$');",
		},
		{
			name:     "$tag$ inside string literals",
			sql:      "INSERT INTO t VALUES ('a $tag$ b'); SELECT public.fn(); INSERT INTO t VALUES ('c $tag$ public.x');",
			stripped: "INSERT INTO t VALUES ('a $tag$ b'); SELECT fn(); INSERT INTO t VALUES ('c $tag$ public.x');",
		},
		{
			name:     "$$ inside a string literal with a doubled quote",
			sql:      "INSERT INTO t VALUES ('it''s $$ public.a'); SELECT public.fn(); INSERT INTO t VALUES ('$$');",
			stripped: "INSERT INTO t VALUES ('it''s $$ public.a'); SELECT fn(); INSERT INTO t VALUES ('$$');",
		},
		{
			name:     "$$ inside line comments",
			sql:      "-- costs $$ here\nCREATE TABLE public.t (id int); -- more $$\nCREATE TABLE public.u (id int);",
			stripped: "-- costs $$ here\nCREATE TABLE t (id int); -- more $$\nCREATE TABLE u (id int);",
		},
		{
			name:     "$$ inside block comments",
			sql:      "/* a $$ b */ CREATE TABLE public.t (id int); /* c $$ d */ CREATE TABLE public.u (id int);",
			stripped: "/* a $$ b */ CREATE TABLE t (id int); /* c $$ d */ CREATE TABLE u (id int);",
		},
		{
			name:     "$$ inside double-quoted identifiers",
			sql:      `CREATE TABLE public."a $$ b" (id int); CREATE TABLE public.t (id int); CREATE TABLE public."c $$ d" (id int);`,
			stripped: `CREATE TABLE "a $$ b" (id int); CREATE TABLE t (id int); CREATE TABLE "c $$ d" (id int);`,
		},
		{
			name:     "$$ inside a double-quoted identifier with an escaped quote",
			sql:      `SELECT "a "" $$ b" FROM public.t; SELECT "c $$" FROM public.u;`,
			stripped: `SELECT "a "" $$ b" FROM t; SELECT "c $$" FROM u;`,
		},
		{
			name:     "$$ inside escape strings with a backslash-escaped quote",
			sql:      `INSERT INTO t VALUES (E'it\'s $$ public.a'); SELECT public.fn(); INSERT INTO t VALUES (E'\' $$ public.b');`,
			stripped: `INSERT INTO t VALUES (E'it\'s $$ public.a'); SELECT fn(); INSERT INTO t VALUES (E'\' $$ public.b');`,
		},
		{
			name: "function body after a string literal that contains $$",
			sql:  "COMMENT ON TABLE public.t IS 'costs $$'; CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS $$ SELECT public.g() $$;",
			segments: []dollarQuotedSegment{
				{text: "COMMENT ON TABLE public.t IS 'costs $$'; CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS ", quoted: false},
				{text: "$$ SELECT public.g() $$", quoted: true},
				{text: ";", quoted: false},
			},
			stripped: "COMMENT ON TABLE t IS 'costs $$'; CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT public.g() $$;",
		},
		{
			name: "function body after a comment and a quoted identifier that contain $$",
			sql:  "-- price in $$\nCREATE FUNCTION public.\"f $$\"() RETURNS int LANGUAGE sql AS $body$ SELECT public.g() $body$;",
			segments: []dollarQuotedSegment{
				{text: "-- price in $$\nCREATE FUNCTION public.\"f $$\"() RETURNS int LANGUAGE sql AS ", quoted: false},
				{text: "$body$ SELECT public.g() $body$", quoted: true},
				{text: ";", quoted: false},
			},
			stripped: "-- price in $$\nCREATE FUNCTION \"f $$\"() RETURNS int LANGUAGE sql AS $body$ SELECT public.g() $body$;",
		},
		{
			name: "function body after a nested block comment that holds an apostrophe",
			sql:  "/* a /* b */ don't */\nCREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$;\nCREATE TABLE public.u (c text DEFAULT 'see public.x');",
			segments: []dollarQuotedSegment{
				{text: "/* a /* b */ don't */\nCREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS ", quoted: false},
				{text: "$$ SELECT 1 $$", quoted: true},
				{text: ";\nCREATE TABLE public.u (c text DEFAULT 'see public.x');", quoted: false},
			},
			stripped: "/* a /* b */ don't */\nCREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$;\nCREATE TABLE u (c text DEFAULT 'see public.x');",
		},
		{
			name: "function body after an escape string continued on the next line",
			sql:  "SELECT E'a'\n'b\\'c';\nCREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$;\nCREATE TABLE public.u (c text DEFAULT 'see public.x');",
			segments: []dollarQuotedSegment{
				{text: "SELECT E'a'\n'b\\'c';\nCREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS ", quoted: false},
				{text: "$$ SELECT 1 $$", quoted: true},
				{text: ";\nCREATE TABLE public.u (c text DEFAULT 'see public.x');", quoted: false},
			},
			stripped: "SELECT E'a'\n'b\\'c';\nCREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$;\nCREATE TABLE u (c text DEFAULT 'see public.x');",
		},
		{
			name: "quotes and comment markers inside a body do not hide its closing tag",
			sql:  "CREATE FUNCTION public.f() RETURNS text LANGUAGE sql AS $$ SELECT 'don''t' || ' -- \" /* $$; SELECT public.g('$$');",
			segments: []dollarQuotedSegment{
				{text: "CREATE FUNCTION public.f() RETURNS text LANGUAGE sql AS ", quoted: false},
				{text: "$$ SELECT 'don''t' || ' -- \" /* $$", quoted: true},
				{text: "; SELECT public.g('$$');", quoted: false},
			},
			stripped: "CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$ SELECT 'don''t' || ' -- \" /* $$; SELECT g('$$');",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := tt.segments
			if want == nil {
				want = unquoted(tt.sql)
			}
			if got := splitDollarQuotedSegments(tt.sql); !reflect.DeepEqual(got, want) {
				t.Errorf("splitDollarQuotedSegments(%q)\n  got:  %+v\n  want: %+v", tt.sql, got, want)
			}
			if got := stripSchemaQualifications(tt.sql, "public"); got != tt.stripped {
				t.Errorf("stripSchemaQualifications(%q, \"public\")\n  got:  %q\n  want: %q", tt.sql, got, tt.stripped)
			}
		})
	}
}

// A long run of $ after a letter is one identifier. Looking back to its start
// from every $ made the scan quadratic: 400,000 of them took over a minute.
func TestSplitDollarQuotedSegments_LongIdentifierIsLinear(t *testing.T) {
	sql := "a" + strings.Repeat("$", 400000)
	start := time.Now()
	got := splitDollarQuotedSegments(sql)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("splitDollarQuotedSegments took %v on %d bytes", elapsed, len(sql))
	}
	if want := []dollarQuotedSegment{{text: sql, quoted: false}}; !reflect.DeepEqual(got, want) {
		t.Errorf("splitDollarQuotedSegments split a single identifier into %d segments", len(got))
	}
}

// A $ continues an identifier that started before it (my$col$name, a$$, AS$$x$$)
// and then opens no dollar-quoted block. A $ after a number or a parameter is
// not part of one, and a tag there still opens a block.
func TestSplitDollarQuotedSegments_DollarAfterIdentifier(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		segments []dollarQuotedSegment // nil: the whole input is one unquoted segment
		stripped string                // stripSchemaQualifications(sql, "public")
	}{
		{
			name:     "identifiers with $ between letters",
			sql:      "SELECT my$col$name FROM public.t; SELECT other$col$ FROM public.u;",
			stripped: "SELECT my$col$name FROM t; SELECT other$col$ FROM u;",
		},
		{
			name:     "identifier that ends in $$",
			sql:      "INSERT INTO t (a$$) VALUES (1);\nCREATE TABLE public.u (id int);",
			stripped: "INSERT INTO t (a$$) VALUES (1);\nCREATE TABLE u (id int);",
		},
		{
			name:     "identifier with a digit before $$",
			sql:      "SELECT a1$$ FROM public.t; SELECT b2$$ FROM public.u;",
			stripped: "SELECT a1$$ FROM t; SELECT b2$$ FROM u;",
		},
		{
			name:     "keyword directly followed by $$ is one identifier",
			sql:      "SELECT 1 AS$$x$$ FROM public.t;",
			stripped: "SELECT 1 AS$$x$$ FROM t;",
		},
		{
			name:     "non-ASCII identifier that ends in $$",
			sql:      "SELECT é$$ FROM public.t; SELECT ñ$$ FROM public.u;",
			stripped: "SELECT é$$ FROM t; SELECT ñ$$ FROM u;",
		},
		{
			name:     "identifier with $ and a digit",
			sql:      "SELECT tbl$1 FROM public.t; SELECT a$1$$ FROM public.u;",
			stripped: "SELECT tbl$1 FROM t; SELECT a$1$$ FROM u;",
		},
		{
			name:     "identifier after a string literal",
			sql:      "SELECT 'a'x$$ FROM public.t; SELECT y$$ FROM public.u;",
			stripped: "SELECT 'a'x$$ FROM t; SELECT y$$ FROM u;",
		},
		{
			name: "function body after an identifier with $",
			sql:  "CREATE FUNCTION public.f(a$$ int) RETURNS int LANGUAGE sql AS $$ SELECT public.g() $$;",
			segments: []dollarQuotedSegment{
				{text: "CREATE FUNCTION public.f(a$$ int) RETURNS int LANGUAGE sql AS ", quoted: false},
				{text: "$$ SELECT public.g() $$", quoted: true},
				{text: ";", quoted: false},
			},
			stripped: "CREATE FUNCTION f(a$$ int) RETURNS int LANGUAGE sql AS $$ SELECT public.g() $$;",
		},
		{
			name: "tag after a parameter opens a block",
			sql:  "SELECT $1$$ public.a $$, public.b;",
			segments: []dollarQuotedSegment{
				{text: "SELECT $1", quoted: false},
				{text: "$$ public.a $$", quoted: true},
				{text: ", public.b;", quoted: false},
			},
			stripped: "SELECT $1$$ public.a $$, b;",
		},
		{
			name: "tag after an integer opens a block",
			sql:  "SELECT 1$$ public.a $$, public.b;",
			segments: []dollarQuotedSegment{
				{text: "SELECT 1", quoted: false},
				{text: "$$ public.a $$", quoted: true},
				{text: ", public.b;", quoted: false},
			},
			stripped: "SELECT 1$$ public.a $$, b;",
		},
		{
			name: "tag after a number with an exponent opens a block",
			sql:  "SELECT 1e5$$ public.a $$, public.b;",
			segments: []dollarQuotedSegment{
				{text: "SELECT 1e5", quoted: false},
				{text: "$$ public.a $$", quoted: true},
				{text: ", public.b;", quoted: false},
			},
			stripped: "SELECT 1e5$$ public.a $$, b;",
		},
		{
			name: "named tag after an integer opens a block",
			sql:  "SELECT 1$a$ public.a $a$, public.b;",
			segments: []dollarQuotedSegment{
				{text: "SELECT 1", quoted: false},
				{text: "$a$ public.a $a$", quoted: true},
				{text: ", public.b;", quoted: false},
			},
			stripped: "SELECT 1$a$ public.a $a$, b;",
		},
		{
			name: "tag after a string literal opens a block",
			sql:  "SELECT 'a'$$ public.a $$, public.b;",
			segments: []dollarQuotedSegment{
				{text: "SELECT 'a'", quoted: false},
				{text: "$$ public.a $$", quoted: true},
				{text: ", public.b;", quoted: false},
			},
			stripped: "SELECT 'a'$$ public.a $$, b;",
		},
		{
			name: "comment right after an identifier that ends in $",
			sql:  "SELECT x$/* $$ */ FROM public.t; DO $$ body $$;",
			segments: []dollarQuotedSegment{
				{text: "SELECT x$/* $$ */ FROM public.t; DO ", quoted: false},
				{text: "$$ body $$", quoted: true},
				{text: ";", quoted: false},
			},
			stripped: "SELECT x$/* $$ */ FROM t; DO $$ body $$;",
		},
		{
			name: "tag right after a closing tag opens a block",
			sql:  "$$a$$$$b$$",
			segments: []dollarQuotedSegment{
				{text: "$$a$$", quoted: true},
				{text: "$$b$$", quoted: true},
			},
			stripped: "$$a$$$$b$$",
		},
		{
			name: "tag right after a closing tag that follows a letter opens a block",
			sql:  "$$ a$$$$ public.b $$ public.c",
			segments: []dollarQuotedSegment{
				{text: "$$ a$$", quoted: true},
				{text: "$$ public.b $$", quoted: true},
				{text: " public.c", quoted: false},
			},
			stripped: "$$ a$$$$ public.b $$ c",
		},
		{
			name: "identifier right after a closing tag",
			sql:  "$$a$$b$$ public.c",
			segments: []dollarQuotedSegment{
				{text: "$$a$$", quoted: true},
				{text: "b$$ public.c", quoted: false},
			},
			stripped: "$$a$$b$$ c",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := tt.segments
			if want == nil {
				want = []dollarQuotedSegment{{text: tt.sql, quoted: false}}
			}
			if got := splitDollarQuotedSegments(tt.sql); !reflect.DeepEqual(got, want) {
				t.Errorf("splitDollarQuotedSegments(%q)\n  got:  %+v\n  want: %+v", tt.sql, got, want)
			}
			if got := stripSchemaQualifications(tt.sql, "public"); got != tt.stripped {
				t.Errorf("stripSchemaQualifications(%q, \"public\")\n  got:  %q\n  want: %q", tt.sql, got, tt.stripped)
			}
		})
	}
}

// splitDollarQuotedSegmentsOnRawText is splitDollarQuotedSegments as it was
// before it learned to skip strings, quoted identifiers and comments, and to
// leave a $ that continues an identifier alone: opening tags are found by a
// regular expression over the raw text.
func splitDollarQuotedSegmentsOnRawText(sql string) []dollarQuotedSegment {
	tagRe := regexp.MustCompile(`\$(?:[a-zA-Z_][a-zA-Z0-9_]*)?\$`)
	var segments []dollarQuotedSegment

	pos := 0
	for pos < len(sql) {
		loc := tagRe.FindStringIndex(sql[pos:])
		if loc == nil {
			segments = append(segments, dollarQuotedSegment{text: sql[pos:], quoted: false})
			break
		}

		openStart := pos + loc[0]
		openEnd := pos + loc[1]
		tag := sql[openStart:openEnd]

		if openStart > pos {
			segments = append(segments, dollarQuotedSegment{text: sql[pos:openStart], quoted: false})
		}

		closeIdx := strings.Index(sql[openEnd:], tag)
		if closeIdx == -1 {
			segments = append(segments, dollarQuotedSegment{text: sql[openStart:], quoted: true})
			pos = len(sql)
		} else {
			closeEnd := openEnd + closeIdx + len(tag)
			segments = append(segments, dollarQuotedSegment{text: sql[openStart:closeEnd], quoted: true})
			pos = closeEnd
		}
	}
	return segments
}

// Text without a single quote, a double quote or a comment marker is split
// exactly as before, unless a tag follows an identifier character. There the
// split changed on purpose (TestSplitDollarQuotedSegments_DollarAfterIdentifier),
// so inputs in which a block used to open right after an identifier character
// are left out of the comparison.
func TestSplitDollarQuotedSegments_UnchangedWithoutQuotesOrComments(t *testing.T) {
	inputs := []string{
		"",
		"$",
		"$$",
		"$$$",
		"$$$$",
		"SELECT $1 + $2 FROM t;",
		"SELECT tbl$1 FROM t;",
		"AS $a$ x $$ y $a$ z $$ w $$;",
		"AS $1a$ body $1a$;",
		"AS $_$ body $_$; AS $a1$ body $a1$;",
		"AS $a$ body $b$ rest",
	}

	pieces := []string{
		"a", "b", "E", "e", "_", "1", "7", " ", " ", "$", "$", "$", ";", ".", "\n",
		"$$", "$a$", "$b$", "$tag$", "$1", "public.", "AS ",
	}
	rng := rand.New(rand.NewSource(20261226))
	for range 5000 {
		var sb strings.Builder
		for n := rng.Intn(24); n > 0; n-- {
			sb.WriteString(pieces[rng.Intn(len(pieces))])
		}
		inputs = append(inputs, sb.String())
	}

	// opensAfterIdentChar reports whether one of the blocks starts right after
	// a character that can be part of an identifier, a digit or a $ included.
	identCharAtEnd := regexp.MustCompile(`[A-Za-z0-9_$]$`)
	opensAfterIdentChar := func(segments []dollarQuotedSegment) bool {
		for i, seg := range segments {
			if seg.quoted && i > 0 && !segments[i-1].quoted && identCharAtEnd.MatchString(segments[i-1].text) {
				return true
			}
		}
		return false
	}

	blocks := 0
	for _, sql := range inputs {
		if strings.ContainsAny(sql, `'"`) || strings.Contains(sql, "--") || strings.Contains(sql, "/*") {
			t.Fatalf("input %q has a quote or a comment marker", sql)
		}
		want := splitDollarQuotedSegmentsOnRawText(sql)
		if opensAfterIdentChar(want) {
			continue
		}
		got := splitDollarQuotedSegments(sql)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("splitDollarQuotedSegments(%q)\n  got:  %+v\n  want: %+v", sql, got, want)
		}
		for _, seg := range want {
			if seg.quoted {
				blocks++
			}
		}
	}
	if blocks < 1000 {
		t.Errorf("compared inputs hold only %d dollar-quoted blocks; the comparison would prove little", blocks)
	}
}

func TestReplaceSchemaInSearchPath(t *testing.T) {
	tests := []struct {
		name         string
		sql          string
		targetSchema string
		tempSchema   string
		expected     string
	}{
		{
			name:         "unquoted with equals",
			sql:          "SET search_path = public, pg_temp",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_20260302_000000_abcd1234",
			expected:     `SET search_path = "pgschema_tmp_20260302_000000_abcd1234", pg_temp`,
		},
		{
			name:         "unquoted with TO",
			sql:          "SET search_path TO public",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_20260302_000000_abcd1234",
			expected:     `SET search_path TO "pgschema_tmp_20260302_000000_abcd1234"`,
		},
		{
			name:         "quoted target schema",
			sql:          `SET search_path = "public", pg_temp`,
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_20260302_000000_abcd1234",
			expected:     `SET search_path = "pgschema_tmp_20260302_000000_abcd1234", pg_temp`,
		},
		{
			name:         "case insensitive schema match",
			sql:          "SET search_path = PUBLIC, pg_temp",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_20260302_000000_abcd1234",
			expected:     `SET search_path = "pgschema_tmp_20260302_000000_abcd1234", pg_temp`,
		},
		{
			name:         "mixed case schema",
			sql:          "SET search_path = Public, pg_temp",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_20260302_000000_abcd1234",
			expected:     `SET search_path = "pgschema_tmp_20260302_000000_abcd1234", pg_temp`,
		},
		{
			name:         "schema not in search_path is no-op",
			sql:          "SET search_path = pg_catalog, pg_temp",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_20260302_000000_abcd1234",
			expected:     "SET search_path = pg_catalog, pg_temp",
		},
		{
			name:         "multiple functions in same SQL",
			sql:          "CREATE FUNCTION f1() RETURNS void LANGUAGE sql SET search_path = public AS $$ SELECT 1; $$;\nCREATE FUNCTION f2() RETURNS void LANGUAGE sql SET search_path = public, pg_temp AS $$ SELECT 2; $$;",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_xxx",
			expected:     "CREATE FUNCTION f1() RETURNS void LANGUAGE sql SET search_path = \"pgschema_tmp_xxx\" AS $$ SELECT 1; $$;\nCREATE FUNCTION f2() RETURNS void LANGUAGE sql SET search_path = \"pgschema_tmp_xxx\", pg_temp AS $$ SELECT 2; $$;",
		},
		{
			name:         "empty target schema returns unchanged",
			sql:          "SET search_path = public, pg_temp",
			targetSchema: "",
			tempSchema:   "pgschema_tmp_xxx",
			expected:     "SET search_path = public, pg_temp",
		},
		{
			name:         "empty temp schema returns unchanged",
			sql:          "SET search_path = public, pg_temp",
			targetSchema: "public",
			tempSchema:   "",
			expected:     "SET search_path = public, pg_temp",
		},
		{
			name:         "no search_path in SQL is no-op",
			sql:          "CREATE TABLE foo (id int);",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_xxx",
			expected:     "CREATE TABLE foo (id int);",
		},
		{
			name:         "non-public target schema",
			sql:          "SET search_path = myschema, public",
			targetSchema: "myschema",
			tempSchema:   "pgschema_tmp_xxx",
			expected:     `SET search_path = "pgschema_tmp_xxx", public`,
		},
		{
			name:         "does not match partial schema names",
			sql:          "SET search_path = public_data, pg_temp",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_xxx",
			expected:     "SET search_path = public_data, pg_temp",
		},
		{
			name:         "does not replace quoted schema with different case",
			sql:          `SET search_path = "PUBLIC", pg_temp`,
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_xxx",
			expected:     `SET search_path = "PUBLIC", pg_temp`,
		},
		{
			name:         "single-line BEGIN ATOMIC function",
			sql:          "CREATE FUNCTION f1() RETURNS int LANGUAGE sql SET search_path = public BEGIN ATOMIC SELECT 1; END;",
			targetSchema: "public",
			tempSchema:   "pgschema_tmp_xxx",
			expected:     `CREATE FUNCTION f1() RETURNS int LANGUAGE sql SET search_path = "pgschema_tmp_xxx" BEGIN ATOMIC SELECT 1; END;`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := replaceSchemaInSearchPath(tt.sql, tt.targetSchema, tt.tempSchema)
			if result != tt.expected {
				t.Errorf("replaceSchemaInSearchPath() =\n%s\nwant:\n%s", result, tt.expected)
			}
		})
	}
}

// Outside dollar-quoted blocks only code is rewritten: a string literal or a
// comment that holds the words of a search_path clause is left alone.
func TestReplaceSchemaInSearchPath_StringsAndComments(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{
			name:     "string literal is unchanged",
			sql:      "INSERT INTO t VALUES ('SET search_path = public, pg_temp');",
			expected: "INSERT INTO t VALUES ('SET search_path = public, pg_temp');",
		},
		{
			name:     "line comment is unchanged",
			sql:      "-- SET search_path = public, pg_temp\nCREATE TABLE t (id int);",
			expected: "-- SET search_path = public, pg_temp\nCREATE TABLE t (id int);",
		},
		{
			name:     "block comment is unchanged",
			sql:      "/* SET search_path = public, pg_temp */ CREATE TABLE t (id int);",
			expected: "/* SET search_path = public, pg_temp */ CREATE TABLE t (id int);",
		},
		{
			name:     "function attribute after a string literal with the same words",
			sql:      "INSERT INTO t VALUES ('SET search_path = public, pg_temp');\nCREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = public AS $$ SELECT 1 $$;",
			expected: "INSERT INTO t VALUES ('SET search_path = public, pg_temp');\nCREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = \"pgschema_tmp_x\" AS $$ SELECT 1 $$;",
		},
		{
			name:     "list with a string literal after the schema",
			sql:      "SET search_path = public, 'x'",
			expected: `SET search_path = "pgschema_tmp_x", 'x'`,
		},
		{
			name:     "list with a string literal before the schema",
			sql:      "SET search_path = '', public, extensions",
			expected: `SET search_path = '', "pgschema_tmp_x", extensions`,
		},
		{
			name:     "list with several string literals before the schema",
			sql:      "SET search_path TO 'a', 'b', public",
			expected: `SET search_path TO 'a', 'b', "pgschema_tmp_x"`,
		},
		{
			name:     "string literal in a list keeps its commas and the schema name",
			sql:      "SET search_path = 'a, public, b', public",
			expected: `SET search_path = 'a, public, b', "pgschema_tmp_x"`,
		},
		{
			name:     "list with a string literal and the body on the same line",
			sql:      "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = '', public AS $$ SELECT 1; $$;",
			expected: "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = '', \"pgschema_tmp_x\" AS $$ SELECT 1; $$;",
		},
		{
			name:     "list ends with its statement after a string literal",
			sql:      "SET search_path = 'x'; SELECT a FROM public, t;",
			expected: "SET search_path = 'x'; SELECT a FROM public, t;",
		},
		{
			name:     "list ends with its line after a string literal",
			sql:      "SET search_path = 'x'\npublic, t",
			expected: "SET search_path = 'x'\npublic, t",
		},
		{
			name:     "list ends with its statement before a list of columns",
			sql:      "SET search_path = 'x'; SELECT a, public, b FROM t;",
			expected: "SET search_path = 'x'; SELECT a, public, b FROM t;",
		},
		{
			name:     "list ends with its statement before string literals on the next line",
			sql:      "SET search_path = 'x';\nSELECT 'a', public, 'b';",
			expected: "SET search_path = 'x';\nSELECT 'a', public, 'b';",
		},
		{
			name:     "list ends with its line after a line comment",
			sql:      "CREATE FUNCTION f() RETURNS record\n  LANGUAGE sql\n  SET search_path = pg_catalog, pg_temp -- pinned\n  RETURN (SELECT ROW(id, public, title) FROM posts LIMIT 1);",
			expected: "CREATE FUNCTION f() RETURNS record\n  LANGUAGE sql\n  SET search_path = pg_catalog, pg_temp -- pinned\n  RETURN (SELECT ROW(id, public, title) FROM posts LIMIT 1);",
		},
		{
			name:     "list ends at the body start before a string literal body",
			sql:      "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = pg_catalog AS 'SELECT 1', public;",
			expected: "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = pg_catalog AS 'SELECT 1', public;",
		},
		{
			name:     "string literal in a list keeps its semicolon",
			sql:      "SET search_path = 'a;b', public",
			expected: `SET search_path = 'a;b', "pgschema_tmp_x"`,
		},
		{
			name:     "block comment between the list and the body start",
			sql:      "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = public /* c */ AS $$ SELECT 1 $$;",
			expected: "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = \"pgschema_tmp_x\" /* c */ AS $$ SELECT 1 $$;",
		},
		{
			name:     "line comment between the list and the body start",
			sql:      "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = public -- c\nAS $$ SELECT 1 $$;",
			expected: "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = \"pgschema_tmp_x\" -- c\nAS $$ SELECT 1 $$;",
		},
		{
			name:     "block comment inside the list",
			sql:      "SET search_path = pg_catalog /* , public */, public",
			expected: `SET search_path = pg_catalog /* , public */, "pgschema_tmp_x"`,
		},
		{
			name:     "quoted schema name that is a comma",
			sql:      `SET search_path = ",", public`,
			expected: `SET search_path = ",", "pgschema_tmp_x"`,
		},
		{
			name:     "quoted schema name that is an apostrophe",
			sql:      `SET search_path = "'", public`,
			expected: `SET search_path = "'", "pgschema_tmp_x"`,
		},
		{
			name:     "quoted schema name that starts like a line comment",
			sql:      `SET search_path = "--x", public`,
			expected: `SET search_path = "--x", "pgschema_tmp_x"`,
		},
		{
			name:     "string literal after a quoted identifier that holds an apostrophe",
			sql:      `CREATE TABLE t ("driver's license" text); INSERT INTO t VALUES ('SET search_path = public');`,
			expected: `CREATE TABLE t ("driver's license" text); INSERT INTO t VALUES ('SET search_path = public');`,
		},
		{
			name:     "body-start words inside a comment in the list",
			sql:      "SET search_path = pg_catalog /* AS */, public",
			expected: "SET search_path = pg_catalog /* AS */, \"pgschema_tmp_x\"",
		},
		{
			name:     "list ends with a carriage return and a line feed",
			sql:      "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = public\r\nAS $$ SELECT 1 $$;",
			expected: "CREATE FUNCTION f() RETURNS int LANGUAGE sql SET search_path = \"pgschema_tmp_x\"\r\nAS $$ SELECT 1 $$;",
		},
		{
			name:     "function body written as a string literal is not rewritten",
			sql:      "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS 'begin set search_path = public; end';",
			expected: "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS 'begin set search_path = public; end';",
		},
		{
			name:     "dollar-quoted block is rewritten whole, comments included",
			sql:      "DO $$ BEGIN SET search_path = public, pg_temp; -- SET search_path TO public\n END $$;",
			expected: "DO $$ BEGIN SET search_path = \"pgschema_tmp_x\", pg_temp; -- SET search_path TO \"pgschema_tmp_x\"\n END $$;",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := replaceSchemaInSearchPath(tt.sql, "public", "pgschema_tmp_x")
			if result != tt.expected {
				t.Errorf("replaceSchemaInSearchPath(%q)\n  got:  %q\n  want: %q", tt.sql, result, tt.expected)
			}
		})
	}
}

func TestBlankStringsAndComments(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		expected string
	}{
		{
			name:     "code is kept",
			text:     "SET search_path = public, pg_temp;",
			expected: "SET search_path = public, pg_temp;",
		},
		{
			name:     "string literal becomes quotes",
			text:     "a 'x, y; z' b",
			expected: "a ''''''''' b",
		},
		{
			name:     "strings with escaped quotes become quotes",
			text:     `a E'x\'y' b 'c''d' e`,
			expected: `a E'''''' b '''''' e`,
		},
		{
			name:     "newline in a string literal is kept",
			text:     "a 'x\ny' b",
			expected: "a ''\n'' b",
		},
		{
			name:     "line comment becomes spaces up to its newline",
			text:     "a -- x 'y\nb",
			expected: "a        \nb",
		},
		{
			name:     "block comment becomes spaces and keeps its newlines",
			text:     "a /* x\ny */ b",
			expected: "a     \n     b",
		},
		{
			name:     "quoted identifier is kept, with the quote or comment marker inside it",
			text:     `"it's" 'x' "a--b" 'y' "c/*d" 'z'`,
			expected: `"it's" ''' "a--b" ''' "c/*d" '''`,
		},
		{
			name:     "nested block comment ends at its own closing marker",
			text:     "a /* x /* y */ 'z */ b 'c'",
			expected: "a " + strings.Repeat(" ", 18) + " b '''",
		},
		{
			name:     "escape string continued on the next line is one literal",
			text:     "E'a'\n  'b\\'c' d 'e'",
			expected: "E'''\n'''''''' d '''",
		},
		{
			name:     "string continued after a line comment is one literal",
			text:     "E'a' -- x\n'b\\'c' d",
			expected: "E''''''''\n'''''' d",
		},
		{
			name:     "string on the same line is not a continuation",
			text:     "E'a' 'b\\'c' d",
			expected: "E''' ''''c'''",
		},
		{
			name:     "line comment ends at a carriage return",
			text:     "a -- x\rb 'c'",
			expected: "a     \rb '''",
		},
		{
			name:     "quoted identifier that is not closed runs to the end",
			text:     `"abc 'x'`,
			expected: `"abc 'x'`,
		},
		{
			name:     "double quote inside a string literal or a comment does not open an identifier",
			text:     "'a\"b' x -- \"\n'c'",
			expected: "''''' x     \n'''",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := blankStringsAndComments(tt.text)
			if result != tt.expected {
				t.Errorf("blankStringsAndComments(%q)\n  got:  %q\n  want: %q", tt.text, result, tt.expected)
			}
		})
	}
}

func TestReplaceSchemaInDefaultPrivileges(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{
			name:     "unquoted schema",
			sql:      "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r;",
			expected: `ALTER DEFAULT PRIVILEGES IN SCHEMA "pgschema_tmp_x" GRANT SELECT ON TABLES TO r;`,
		},
		{
			name:     "quoted schema",
			sql:      `ALTER DEFAULT PRIVILEGES IN SCHEMA "public" GRANT SELECT ON TABLES TO r;`,
			expected: `ALTER DEFAULT PRIVILEGES IN SCHEMA "pgschema_tmp_x" GRANT SELECT ON TABLES TO r;`,
		},
		{
			name:     "schema list with comments and quoted names",
			sql:      `ALTER DEFAULT PRIVILEGES IN /*a*/ SCHEMA "Public", /*b*/ PUBLIC GRANT SELECT ON TABLES TO r;`,
			expected: `ALTER DEFAULT PRIVILEGES IN /*a*/ SCHEMA "Public", /*b*/ "pgschema_tmp_x" GRANT SELECT ON TABLES TO r;`,
		},
		{
			name:     "does not rewrite text inside an identifier",
			sql:      `CREATE TABLE "IN SCHEMA public" (a int);`,
			expected: `CREATE TABLE "IN SCHEMA public" (a int);`,
		},
		{
			name:     "does not match partial schema names",
			sql:      "ALTER DEFAULT PRIVILEGES IN SCHEMA public_data GRANT SELECT ON TABLES TO r;",
			expected: "ALTER DEFAULT PRIVILEGES IN SCHEMA public_data GRANT SELECT ON TABLES TO r;",
		},
		{
			name:     "string literal is unchanged",
			sql:      "INSERT INTO t VALUES ('run ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r');",
			expected: "INSERT INTO t VALUES ('run ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r');",
		},
		{
			name:     "string literal with a quoted schema is unchanged",
			sql:      `INSERT INTO t VALUES ('IN SCHEMA "public"');`,
			expected: `INSERT INTO t VALUES ('IN SCHEMA "public"');`,
		},
		{
			name:     "line comment is unchanged",
			sql:      "-- ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r\nCREATE TABLE t (id int);",
			expected: "-- ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r\nCREATE TABLE t (id int);",
		},
		{
			name:     "statement after a string literal with the same words",
			sql:      "INSERT INTO t VALUES ('run ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r');\nALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r;",
			expected: "INSERT INTO t VALUES ('run ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r');\nALTER DEFAULT PRIVILEGES IN SCHEMA \"pgschema_tmp_x\" GRANT SELECT ON TABLES TO r;",
		},
		{
			name:     "string literal after a quoted identifier that holds an apostrophe",
			sql:      `CREATE TABLE t ("driver's license" text); INSERT INTO t VALUES ('IN SCHEMA public');`,
			expected: `CREATE TABLE t ("driver's license" text); INSERT INTO t VALUES ('IN SCHEMA public');`,
		},
		{
			name:     "statement after a quoted identifier that holds a line comment marker",
			sql:      `CREATE TABLE "a--b" (id int); ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r;`,
			expected: `CREATE TABLE "a--b" (id int); ALTER DEFAULT PRIVILEGES IN SCHEMA "pgschema_tmp_x" GRANT SELECT ON TABLES TO r;`,
		},
		{
			name:     "dollar-quoted block is rewritten whole, strings included",
			sql:      "DO $$ BEGIN ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO r; RAISE NOTICE 'IN SCHEMA public'; END $$;",
			expected: "DO $$ BEGIN ALTER DEFAULT PRIVILEGES IN SCHEMA \"pgschema_tmp_x\" GRANT SELECT ON TABLES TO r; RAISE NOTICE 'IN SCHEMA \"pgschema_tmp_x\"'; END $$;",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := replaceSchemaInDefaultPrivileges(tt.sql, "public", "pgschema_tmp_x")
			if result != tt.expected {
				t.Errorf("replaceSchemaInDefaultPrivileges(%q)\n  got:  %q\n  want: %q", tt.sql, result, tt.expected)
			}
		})
	}
}

func TestStripSchemaQualifications_PreservesStringLiterals(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		schema   string
		expected string
	}{
		{
			name:     "strips schema from table reference",
			sql:      "CREATE TABLE public.items (id int);",
			schema:   "public",
			expected: "CREATE TABLE items (id int);",
		},
		{
			name:     "preserves schema prefix inside single-quoted string",
			sql:      "CREATE POLICY p ON items USING (has_scope('public.manage'));",
			schema:   "public",
			expected: "CREATE POLICY p ON items USING (has_scope('public.manage'));",
		},
		{
			name:     "preserves schema prefix inside string with short schema name",
			sql:      "CREATE POLICY p ON items USING (has_scope('s.manage')) WITH CHECK (has_scope('s.manage'));",
			schema:   "s",
			expected: "CREATE POLICY p ON items USING (has_scope('s.manage')) WITH CHECK (has_scope('s.manage'));",
		},
		{
			name:     "strips schema from identifier but preserves string literal",
			sql:      "CREATE POLICY p ON s.items USING (auth.has_scope('s.manage'));",
			schema:   "s",
			expected: "CREATE POLICY p ON items USING (auth.has_scope('s.manage'));",
		},
		{
			name:     "preserves escaped quotes in string literals",
			sql:      "SELECT 'it''s public.test' FROM public.t;",
			schema:   "public",
			expected: "SELECT 'it''s public.test' FROM t;",
		},
		{
			name:     "handles multiple string literals",
			sql:      "SELECT 'public.a', public.t, 'public.b';",
			schema:   "public",
			expected: "SELECT 'public.a', t, 'public.b';",
		},
		{
			name:     "does not match schema as suffix of longer identifier",
			sql:      "SELECT sales.total, s.items FROM s.orders;",
			schema:   "s",
			expected: "SELECT sales.total, items FROM orders;",
		},
		{
			name:     "strips schema at start of string",
			sql:      "public.t",
			schema:   "public",
			expected: "t",
		},
		{
			name:     "handles apostrophe in line comment followed by schema-qualified identifier",
			sql:      "SELECT 1; -- don't drop public.t\nDROP TABLE public.t;",
			schema:   "public",
			expected: "SELECT 1; -- don't drop public.t\nDROP TABLE t;",
		},
		{
			name:     "handles block comment with apostrophe",
			sql:      "/* it's public.t */ DROP TABLE public.t;",
			schema:   "public",
			expected: "/* it's public.t */ DROP TABLE t;",
		},
		{
			name:     "handles block comment without apostrophe",
			sql:      "/* drop public.t */ DROP TABLE public.t;",
			schema:   "public",
			expected: "/* drop public.t */ DROP TABLE t;",
		},
		{
			name:     "E-string with backslash-escaped quote",
			sql:      "SELECT E'it\\'s public.test' FROM public.t;",
			schema:   "public",
			expected: "SELECT E'it\\'s public.test' FROM t;",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := stripSchemaQualifications(tt.sql, tt.schema)
			if result != tt.expected {
				t.Errorf("stripSchemaQualifications(%q, %q)\n  got:  %q\n  want: %q", tt.sql, tt.schema, result, tt.expected)
			}
		})
	}
}

func TestStripSchemaQualifications_EscapeStrings(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{
			name:     "E-string with backslash-escaped quote is preserved",
			sql:      `INSERT INTO t VALUES (E'it\'s public.country');`,
			expected: `INSERT INTO t VALUES (E'it\'s public.country');`,
		},
		{
			name:     "lowercase e-string ending in an escaped backslash closes at the next quote",
			sql:      `INSERT INTO t VALUES (e'a\\', 'public.x');`,
			expected: `INSERT INTO t VALUES (e'a\\', 'public.x');`,
		},
		{
			name:     "ordinary string with doubled quote is preserved",
			sql:      `INSERT INTO t VALUES ('it''s public.x');`,
			expected: `INSERT INTO t VALUES ('it''s public.x');`,
		},
		{
			name:     "backslash is not an escape in an ordinary string",
			sql:      `INSERT INTO t VALUES ('a\', public.fn());`,
			expected: `INSERT INTO t VALUES ('a\', fn());`,
		},
		{
			name:     "e-string with an escaped backslash then an escaped quote is preserved",
			sql:      `INSERT INTO t VALUES (e'a\\\' public.x');`,
			expected: `INSERT INTO t VALUES (e'a\\\' public.x');`,
		},
		{
			name:     "E ending an identifier does not start an escape string",
			sql:      `SELECT nameE'a\', public.fn();`,
			expected: `SELECT nameE'a\', fn();`,
		},
		{
			name:     "E ending a non-ASCII identifier does not start an escape string",
			sql:      `SELECT éE'a\', public.fn();`,
			expected: `SELECT éE'a\', fn();`,
		},
		{
			name:     "escape string at the start of the text",
			sql:      `E'it\'s public.x' || public.f()`,
			expected: `E'it\'s public.x' || f()`,
		},
		{
			name:     "escape string right after a dollar-quoted block",
			sql:      `$$a$$E'it\'s public.x' || public.f()`,
			expected: `$$a$$E'it\'s public.x' || f()`,
		},
		{
			name:     "escape string cut off after a backslash",
			sql:      `SELECT public.a, E'\`,
			expected: `SELECT a, E'\`,
		},
		{
			name:     "escape string continued on the next line",
			sql:      "INSERT INTO t VALUES (E'a'\n'it\\'s public.x'); SELECT public.f();",
			expected: "INSERT INTO t VALUES (E'a'\n'it\\'s public.x'); SELECT f();",
		},
		{
			name:     "code is stripped and the string after it is preserved",
			sql:      `INSERT INTO public.t VALUES ('public.t');`,
			expected: `INSERT INTO t VALUES ('public.t');`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := stripSchemaQualifications(tt.sql, "public")
			if result != tt.expected {
				t.Errorf("stripSchemaQualifications(%q, %q)\n  got:  %q\n  want: %q", tt.sql, "public", result, tt.expected)
			}
		})
	}
}

// A double-quoted identifier is code: a quote or a comment marker inside it does
// not start a string literal or a comment, and its schema qualifier is stripped.
func TestStripSchemaQualifications_QuotedIdentifiers(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{
			name:     "string literal after a quoted identifier that holds an apostrophe",
			sql:      `CREATE TABLE t ("driver's license" text); INSERT INTO t VALUES ('see public.users');`,
			expected: `CREATE TABLE t ("driver's license" text); INSERT INTO t VALUES ('see public.users');`,
		},
		{
			name:     "code after a quoted identifier that holds an apostrophe",
			sql:      `SELECT "it's" FROM public.t;`,
			expected: `SELECT "it's" FROM t;`,
		},
		{
			name:     "apostrophe after an escaped quote in a quoted identifier",
			sql:      `SELECT "a""b'c" FROM public.t; INSERT INTO t VALUES ('public.x');`,
			expected: `SELECT "a""b'c" FROM t; INSERT INTO t VALUES ('public.x');`,
		},
		{
			name:     "line comment marker in a quoted identifier",
			sql:      `CREATE TABLE public."a--b" (id int); CREATE TABLE public.t (id int);`,
			expected: `CREATE TABLE "a--b" (id int); CREATE TABLE t (id int);`,
		},
		{
			name:     "block comment marker in a quoted identifier",
			sql:      `CREATE TABLE public."a/*b" (id int); CREATE TABLE public.t (id int);`,
			expected: `CREATE TABLE "a/*b" (id int); CREATE TABLE t (id int);`,
		},
		{
			name:     "quoted schema is stripped from quoted and unquoted objects",
			sql:      `SELECT * FROM "public"."t" JOIN "public".u ON true;`,
			expected: `SELECT * FROM "t" JOIN u ON true;`,
		},
		{
			name:     "schema is stripped from a quoted object that holds an apostrophe",
			sql:      `CREATE TABLE public."my'tbl" (id int); CREATE TABLE public.u (id int);`,
			expected: `CREATE TABLE "my'tbl" (id int); CREATE TABLE u (id int);`,
		},
		{
			name:     "quoted identifier that is not closed runs to the end",
			sql:      `SELECT public.a, "it's`,
			expected: `SELECT a, "it's`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := stripSchemaQualifications(tt.sql, "public")
			if result != tt.expected {
				t.Errorf("stripSchemaQualifications(%q, %q)\n  got:  %q\n  want: %q", tt.sql, "public", result, tt.expected)
			}
		})
	}
}

func TestEnhanceApplyError(t *testing.T) {
	sql := "CREATE TABLE foo (id int);\nCREATE TABLE bar (\n  name text\n);\nSELECT 1;\nCREATE TABLE baz (id int);"

	t.Run("pgError with position", func(t *testing.T) {
		// Position points to "SELECT" on line 5
		pos := int32(strings.Index(sql, "SELECT 1") + 1) // 1-based
		pgErr := &pgconn.PgError{
			Message:  "syntax error at or near \"SELECT\"",
			Code:     "42601",
			Position: pos,
		}
		enhanced := enhanceApplyError(pgErr, sql)
		errMsg := enhanced.Error()

		if !strings.Contains(errMsg, "line 5") {
			t.Errorf("expected error to mention line 5, got: %s", errMsg)
		}
		if !strings.Contains(errMsg, "SELECT 1") {
			t.Errorf("expected error to contain the offending line, got: %s", errMsg)
		}
		// Should still contain original error
		if !strings.Contains(errMsg, "syntax error") {
			t.Errorf("expected error to contain original message, got: %s", errMsg)
		}
	})

	t.Run("multi-byte UTF-8 position", func(t *testing.T) {
		// PostgreSQL Position counts characters, not bytes.
		// "café" is 4 characters but 5 bytes (é is 2 bytes in UTF-8).
		mbSQL := "-- café\nSELECT 1;"
		// "SELECT" starts at character position 9 (1-based): "-- café\n" = 8 chars
		pgErr := &pgconn.PgError{
			Message:  "syntax error",
			Code:     "42601",
			Position: 9,
		}
		enhanced := enhanceApplyError(pgErr, mbSQL)
		errMsg := enhanced.Error()

		if !strings.Contains(errMsg, "line 2, column 1") {
			t.Errorf("expected line 2, column 1 for multi-byte SQL, got: %s", errMsg)
		}
		if !strings.Contains(errMsg, "SELECT 1") {
			t.Errorf("expected snippet to contain the error line, got: %s", errMsg)
		}
	})

	t.Run("non-pg error passes through", func(t *testing.T) {
		origErr := fmt.Errorf("some other error")
		result := enhanceApplyError(origErr, sql)
		if result != origErr {
			t.Errorf("expected same error instance, got: %s", result.Error())
		}
	})

	t.Run("pgError without position passes through", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: "some error",
			Code:    "42601",
		}
		result := enhanceApplyError(pgErr, sql)
		if result != pgErr {
			t.Errorf("expected same error instance, got: %s", result.Error())
		}
	})
}

func TestHintExtensionDependency(t *testing.T) {
	const hint = "this schema may depend on a PostgreSQL extension"

	t.Run("undefined_object gets hint", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: `data type uuid has no default operator class for access method "gist"`,
			Code:    "42704",
		}
		result := hintExtensionDependency(pgErr, hint)
		if !strings.Contains(result.Error(), "Hint: "+hint) {
			t.Errorf("expected hint to be appended, got: %s", result.Error())
		}
		// Original error must remain unwrappable
		var unwrapped *pgconn.PgError
		if !errors.As(result, &unwrapped) {
			t.Error("expected wrapped error to preserve PgError")
		}
	})

	t.Run("undefined_function gets hint", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: "function gen_random_uuid() does not exist",
			Code:    "42883",
		}
		result := hintExtensionDependency(pgErr, hint)
		if !strings.Contains(result.Error(), "Hint: "+hint) {
			t.Errorf("expected hint to be appended, got: %s", result.Error())
		}
	})

	t.Run("hint applies after enhanceApplyError wrapping", func(t *testing.T) {
		sql := "CREATE TABLE foo (v citext);"
		pgErr := &pgconn.PgError{
			Message:  `type "citext" does not exist`,
			Code:     "42704",
			Position: int32(strings.Index(sql, "citext") + 1),
		}
		result := hintExtensionDependency(enhanceApplyError(pgErr, sql), hint)
		if !strings.Contains(result.Error(), "Hint: "+hint) {
			t.Errorf("expected hint on enhanced error, got: %s", result.Error())
		}
	})

	t.Run("other SQLSTATE passes through", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: "syntax error",
			Code:    "42601",
		}
		result := hintExtensionDependency(pgErr, hint)
		if result != error(pgErr) {
			t.Errorf("expected same error instance, got: %s", result.Error())
		}
	})

	t.Run("non-pg error passes through", func(t *testing.T) {
		origErr := fmt.Errorf("some other error")
		result := hintExtensionDependency(origErr, hint)
		if result != origErr {
			t.Errorf("expected same error instance, got: %s", result.Error())
		}
	})
}

func TestHintCrossSchemaReference(t *testing.T) {
	const hint = "this schema may reference objects in another schema"

	t.Run("invalid_schema_name gets hint", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: `schema "auth" does not exist`,
			Code:    "3F000",
		}
		result := hintCrossSchemaReference(pgErr, hint)
		if !strings.Contains(result.Error(), "Hint: "+hint) {
			t.Errorf("expected hint to be appended, got: %s", result.Error())
		}
		var unwrapped *pgconn.PgError
		if !errors.As(result, &unwrapped) {
			t.Error("expected wrapped error to preserve PgError")
		}
	})

	t.Run("undefined_table gets hint", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: `relation "auth.users" does not exist`,
			Code:    "42P01",
		}
		result := hintCrossSchemaReference(pgErr, hint)
		if !strings.Contains(result.Error(), "Hint: "+hint) {
			t.Errorf("expected hint to be appended, got: %s", result.Error())
		}
	})

	t.Run("hint applies after enhanceApplyError wrapping", func(t *testing.T) {
		sql := "CREATE TABLE users (id uuid REFERENCES auth.users(id));"
		pgErr := &pgconn.PgError{
			Message:  `schema "auth" does not exist`,
			Code:     "3F000",
			Position: int32(strings.Index(sql, "auth.users") + 1),
		}
		result := hintCrossSchemaReference(enhanceApplyError(pgErr, sql), hint)
		if !strings.Contains(result.Error(), "Hint: "+hint) {
			t.Errorf("expected hint on enhanced error, got: %s", result.Error())
		}
	})

	t.Run("extension SQLSTATE is not hinted", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: `type "citext" does not exist`,
			Code:    "42704",
		}
		result := hintCrossSchemaReference(pgErr, hint)
		if result != error(pgErr) {
			t.Errorf("expected same error instance, got: %s", result.Error())
		}
	})

	t.Run("other SQLSTATE passes through", func(t *testing.T) {
		pgErr := &pgconn.PgError{
			Message: "syntax error",
			Code:    "42601",
		}
		result := hintCrossSchemaReference(pgErr, hint)
		if result != error(pgErr) {
			t.Errorf("expected same error instance, got: %s", result.Error())
		}
	})

	t.Run("non-pg error passes through", func(t *testing.T) {
		origErr := fmt.Errorf("some other error")
		result := hintCrossSchemaReference(origErr, hint)
		if result != origErr {
			t.Errorf("expected same error instance, got: %s", result.Error())
		}
	})
}

func TestQualifyFunctionBodiesWithTempSchema(t *testing.T) {
	const tmp = "pgschema_tmp_x"
	tests := []struct {
		name     string
		sql      string
		objects  map[string]bool
		expected string
	}{
		{
			name:     "function body qualifiers point at temp schema",
			sql:      `CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$ SELECT n FROM public.name JOIN "public"."Rank" r ON true $$;`,
			expected: `CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$ SELECT n FROM pgschema_tmp_x.name JOIN "pgschema_tmp_x"."Rank" r ON true $$;`,
		},
		{
			name:     "tagged dollar quote and lowercase as",
			sql:      "CREATE PROCEDURE p() LANGUAGE plpgsql as $body$ BEGIN DELETE FROM public.t; END $body$;",
			expected: "CREATE PROCEDURE p() LANGUAGE plpgsql as $body$ BEGIN DELETE FROM pgschema_tmp_x.t; END $body$;",
		},
		{
			name:     "comments between AS and the body",
			sql:      "CREATE FUNCTION f() RETURNS int LANGUAGE sql AS -- note\n /* more */ $$ SELECT 1 FROM public.t $$;",
			expected: "CREATE FUNCTION f() RETURNS int LANGUAGE sql AS -- note\n /* more */ $$ SELECT 1 FROM pgschema_tmp_x.t $$;",
		},
		{
			name:     "other schemas and longer identifiers are preserved",
			sql:      `CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 FROM auth.users, notpublic.t $$;`,
			expected: `CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 FROM auth.users, notpublic.t $$;`,
		},
		{
			name:     "dollar-quoted text that is not a function body is preserved",
			sql:      `COMMENT ON TABLE t IS $$see public.t$$; DO $$ BEGIN PERFORM 1 FROM public.t; END $$;`,
			expected: `COMMENT ON TABLE t IS $$see public.t$$; DO $$ BEGIN PERFORM 1 FROM public.t; END $$;`,
		},
		{
			name:     "only listed objects are rewritten",
			sql:      `CREATE FUNCTION f(text) RETURNS text LANGUAGE sql AS $$ SELECT public.unaccent($1) FROM public.Name, public."Rank" $$;`,
			objects:  map[string]bool{"name": true, "Rank": true},
			expected: `CREATE FUNCTION f(text) RETURNS text LANGUAGE sql AS $$ SELECT public.unaccent($1) FROM pgschema_tmp_x.Name, pgschema_tmp_x."Rank" $$;`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := qualifyFunctionBodiesWithTempSchema(tt.sql, "public", tmp, tt.objects)
			if got != tt.expected {
				t.Errorf("got:\n%s\nexpected:\n%s", got, tt.expected)
			}
		})
	}
}

func TestExtractCreatedObjectNames(t *testing.T) {
	sql := `
CREATE TABLE IF NOT EXISTS name (id bigint);
CREATE UNLOGGED TABLE "Rank" (id bigint);
CREATE OR REPLACE FUNCTION Find_Rank(id bigint) RETURNS text LANGUAGE sql AS $$ CREATE TABLE ignored (id int) $$;
CREATE MATERIALIZED VIEW IF NOT EXISTS name_mv AS SELECT 1;
CREATE INDEX idx ON name (id);
CREATE TABLE pgschema_tmp_x."Qualified" (id bigint);
CREATE TYPE "pgschema_tmp_x" . status AS ENUM ('a');
`
	got := extractCreatedObjectNames(sql)
	expected := []string{"name", "Rank", "find_rank", "name_mv", "Qualified", "status"}
	if len(got) != len(expected) {
		t.Errorf("got %v, expected %v", got, expected)
	}
	for _, name := range expected {
		if !got[name] {
			t.Errorf("missing %q in %v", name, got)
		}
	}
}

func TestQualifyShadowedReferences(t *testing.T) {
	catalogNames := map[string]bool{"name": true, "text": true}
	sql := `CREATE TABLE public.name (id bigint);
CREATE TABLE public.other (n public.name, m public.other);
CREATE FUNCTION f(nm public.name, x "public"."name", s text) RETURNS SETOF public.name
LANGUAGE sql AS $$ SELECT * FROM public.name $$;
COMMENT ON FUNCTION f IS 'public.name';`
	want := `CREATE TABLE "tmp".name (id bigint);
CREATE TABLE public.other (n "tmp".name, m public.other);
CREATE FUNCTION f(nm "tmp".name, x "tmp"."name", s text) RETURNS SETOF "tmp".name
LANGUAGE sql AS $$ SELECT * FROM public.name $$;
COMMENT ON FUNCTION f IS 'public.name';`
	if got := qualifyShadowedReferences(sql, "public", "tmp", catalogNames); got != want {
		t.Errorf("qualifyShadowedReferences() =\n%s\nwant:\n%s", got, want)
	}

	// An apostrophe inside a quoted identifier does not open a string literal.
	quotedIdent := `CREATE TABLE public.name ("driver's license" text);
COMMENT ON TABLE public.name IS 'see public.name';`
	wantQuotedIdent := `CREATE TABLE "tmp".name ("driver's license" text);
COMMENT ON TABLE "tmp".name IS 'see public.name';`
	if got := qualifyShadowedReferences(quotedIdent, "public", "tmp", catalogNames); got != wantQuotedIdent {
		t.Errorf("qualifyShadowedReferences() =\n%s\nwant:\n%s", got, wantQuotedIdent)
	}

	// No created object shares a pg_catalog type name: unchanged.
	plain := "CREATE TABLE public.t (n name);\nCREATE FUNCTION g(x public.t) RETURNS text LANGUAGE sql AS $$ SELECT 'a' $$;"
	if got := qualifyShadowedReferences(plain, "public", "tmp", catalogNames); got != plain {
		t.Errorf("qualifyShadowedReferences() changed SQL without shadowed types:\n%s", got)
	}
}

func TestQualifyWriteTargets(t *testing.T) {
	const tmp = "pgschema_tmp_1"
	for name, tc := range map[string]struct{ sql, want string }{
		"bare name":             {`INSERT INTO country VALUES ('AU');`, `INSERT INTO "pgschema_tmp_1".country VALUES ('AU');`},
		"quoted name":           {`insert into "Country Code" (code) values ('AU');`, `insert into "pgschema_tmp_1"."Country Code" (code) values ('AU');`},
		"name with a dot in it": {`INSERT INTO "a.b" VALUES (1);`, `INSERT INTO "pgschema_tmp_1"."a.b" VALUES (1);`},
		"non-ASCII name":        {`INSERT INTO país VALUES (1);`, `INSERT INTO "pgschema_tmp_1".país VALUES (1);`},
		"other schema":          {`INSERT INTO other.country VALUES ('AU');`, `INSERT INTO other.country VALUES ('AU');`},
		"other schema, spaced":  {`INSERT INTO "Other" . country VALUES ('AU');`, `INSERT INTO "Other" . country VALUES ('AU');`},
		"comment and line break between the key words": {
			"INSERT -- rows\n  /* here */ INTO country VALUES ('AU');",
			"INSERT -- rows\n  /* here */ INTO \"pgschema_tmp_1\".country VALUES ('AU');",
		},
		"several statements": {
			`INSERT INTO a VALUES (1); INSERT INTO b SELECT * FROM a;`,
			`INSERT INTO "pgschema_tmp_1".a VALUES (1); INSERT INTO "pgschema_tmp_1".b SELECT * FROM a;`,
		},
		"in a CTE": {
			`WITH moved AS (INSERT INTO a VALUES (1) RETURNING id) SELECT * FROM moved;`,
			`WITH moved AS (INSERT INTO "pgschema_tmp_1".a VALUES (1) RETURNING id) SELECT * FROM moved;`,
		},
		"text that reads like one": {
			`INSERT INTO note VALUES ('INSERT INTO country'); -- INSERT INTO country`,
			`INSERT INTO "pgschema_tmp_1".note VALUES ('INSERT INTO country'); -- INSERT INTO country`,
		},
		"dollar-quoted value": {
			`INSERT INTO note VALUES ($$INSERT INTO country$$);`,
			`INSERT INTO "pgschema_tmp_1".note VALUES ($$INSERT INTO country$$);`,
		},
		"function body is left alone": {
			`CREATE FUNCTION log() RETURNS void LANGUAGE sql AS $$ INSERT INTO audit VALUES (1) $$;`,
			`CREATE FUNCTION log() RETURNS void LANGUAGE sql AS $$ INSERT INTO audit VALUES (1) $$;`,
		},
		// Nothing is written there while loading, and audit may be a table of
		// another schema.
		"BEGIN ATOMIC body": {
			`CREATE FUNCTION log() RETURNS void LANGUAGE sql BEGIN ATOMIC INSERT INTO audit VALUES (1); INSERT INTO public /* x */ . b VALUES (CASE WHEN true THEN 1 END); END; INSERT INTO a VALUES (1);`,
			`CREATE FUNCTION log() RETURNS void LANGUAGE sql BEGIN ATOMIC INSERT INTO audit VALUES (1); INSERT INTO "pgschema_tmp_1" /* x */ . b VALUES (CASE WHEN true THEN 1 END); END; INSERT INTO "pgschema_tmp_1".a VALUES (1);`,
		},
		"rule": {
			`CREATE RULE r AS ON INSERT TO a DO ALSO INSERT INTO audit VALUES (1); INSERT INTO a VALUES (1);`,
			`CREATE RULE r AS ON INSERT TO a DO ALSO INSERT INTO audit VALUES (1); INSERT INTO "pgschema_tmp_1".a VALUES (1);`,
		},
		"quoted identifier containing keywords": {
			`SELECT "INSERT INTO name", "x""INSERT INTO hi" FROM x;`,
			`SELECT "INSERT INTO name", "x""INSERT INTO hi" FROM x;`,
		},
		"keyword inside another identifier": {
			`SELECT a$insert INTO dest; SELECT éinsert INTO dest;`,
			`SELECT a$insert INTO dest; SELECT éinsert INTO dest;`,
		},
		"managed schema separated by comments": {
			`INSERT INTO PUBLIC /* here */ . country VALUES (1);`,
			`INSERT INTO "pgschema_tmp_1" /* here */ . country VALUES (1);`,
		},
		"quoted target with no space": {
			`INSERT INTO"x""y" VALUES (1);`,
			`INSERT INTO"pgschema_tmp_1"."x""y" VALUES (1);`,
		},
		"not an INSERT statement": {
			`GRANT INSERT ON country TO app; CREATE TRIGGER t AFTER INSERT ON country FOR EACH ROW EXECUTE FUNCTION f(); SELECT 1 INTO reinsert_into;`,
			`GRANT INSERT ON country TO app; CREATE TRIGGER t AFTER INSERT ON country FOR EACH ROW EXECUTE FUNCTION f(); SELECT 1 INTO reinsert_into;`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := qualifyWriteTargets(tc.sql, "public", tmp); got != tc.want {
				t.Errorf("qualifyWriteTargets(%q)\n got: %s\nwant: %s", tc.sql, got, tc.want)
			}
		})
	}
	if got := qualifyWriteTargets(`INSERT INTO a VALUES (1);`, "public", ""); got != `INSERT INTO a VALUES (1);` {
		t.Errorf("without a temporary schema: got %s", got)
	}
}

// The other statements that change rows are kept in the temporary schema like
// INSERT. In a case, @ stands where the temporary schema is to be written.
func TestQualifyWriteTargets_OtherStatements(t *testing.T) {
	for name, marked := range map[string]string{
		"update":                `UPDATE @country SET name = 'x' WHERE code = 'AU';`,
		"update with an alias":  `UPDATE @country AS c SET name = 'x'; update @"Country Code" c set code = 'AU';`,
		"update only":           "UPDATE ONLY @country SET name = 'x'; update\n  only -- rows\n  @country set name = 'x';",
		"update only in parens": `UPDATE ONLY (@country) SET name = 'x'; UPDATE ONLY ( @"a.b" ) SET x = 1;`,
		"update from":           `UPDATE @country SET name = s.name FROM source s WHERE s.code = country.code;`,
		"delete":                `DELETE FROM @country WHERE code = 'AU'; delete /* all */ from @país;`,
		"delete only":           `DELETE FROM ONLY @country; DELETE FROM ONLY (@country) USING source s WHERE s.code = country.code;`,
		"truncate":              `TRUNCATE @country; truncate table @"Country Code";`,
		"truncate several":      `TRUNCATE TABLE ONLY @country, @city *, other.region, ONLY (@"a.b"), @z RESTART IDENTITY CASCADE; TRUNCATE @a,@b;`,
		"merge": `MERGE INTO @country c USING source s ON s.code = c.code
			WHEN MATCHED AND s.gone THEN DELETE
			WHEN MATCHED THEN UPDATE SET name = s.name
			WHEN NOT MATCHED THEN INSERT (code, name) VALUES (s.code, s.name);`,
		"merge only":        `MERGE INTO ONLY @country USING source ON false WHEN NOT MATCHED THEN DO NOTHING;`,
		"copy from":         `COPY @country FROM '/tmp/country.csv'; copy @country (code, name) from program 'cat country.csv' with (format csv); COPY BINARY @country FROM '/tmp/country';`,
		"copy of a query":   `COPY (SELECT * FROM country) TO '/tmp/country.csv';`,
		"upsert":            `INSERT INTO @country VALUES ('AU', 'x') ON CONFLICT (code) DO UPDATE SET name = excluded.name;`,
		"other schema":      `UPDATE other.country SET name = 'x'; DELETE FROM "Other" . country; TRUNCATE other.country; MERGE INTO other.country USING s ON false WHEN NOT MATCHED THEN DO NOTHING; COPY other.country FROM '/tmp/x';`,
		"several":           `DELETE FROM @a; UPDATE @b SET x = 1; TRUNCATE @c; INSERT INTO @d SELECT * FROM a;`,
		"in a CTE":          `WITH gone AS (DELETE FROM @a RETURNING id), moved AS MATERIALIZED (UPDATE @b SET x = 1 RETURNING id) UPDATE @c SET x = 2 WHERE id IN (SELECT id FROM gone);`,
		"explained":         `EXPLAIN ANALYZE UPDATE @a SET x = 1; EXPLAIN (ANALYZE, VERBOSE) UPDATE @b SET x = 1; EXPLAIN ANALYZE VERBOSE DELETE FROM @c;`,
		"prepared":          `PREPARE p AS UPDATE @a SET x = 1; PREPARE q (integer) AS DELETE FROM @b WHERE id = $1;`,
		"copy of an update": `COPY (UPDATE @a SET x = 1 RETURNING id) TO '/tmp/a.csv';`,
		"text that reads like one": `UPDATE @note SET body = 'DELETE FROM country; TRUNCATE country'; -- UPDATE country SET x = 1
			/* TRUNCATE country; */ SELECT $$COPY country FROM '/tmp/x'$$;`,
		"function body is left alone": `CREATE FUNCTION clear() RETURNS void LANGUAGE sql AS $$ UPDATE audit SET n = 0; DELETE FROM audit; TRUNCATE audit $$;
			DO $$ BEGIN UPDATE audit SET n = 0; DELETE FROM audit; END $$;`,
		// Nothing is written there while loading, and audit may be a table of
		// another schema.
		"BEGIN ATOMIC body": `CREATE FUNCTION clear() RETURNS void LANGUAGE sql BEGIN ATOMIC UPDATE audit SET n = 0; DELETE FROM audit; UPDATE audit SET n = 1; END; UPDATE @a SET x = 1;`,
		"rule":              `CREATE RULE r AS ON UPDATE TO a DO ALSO UPDATE audit SET n = n + 1; CREATE RULE d AS ON DELETE TO a DO INSTEAD DELETE FROM audit; DELETE FROM @a;`,
		"privileges": `GRANT UPDATE ON country TO app; GRANT SELECT, UPDATE, DELETE, TRUNCATE ON country TO app; GRANT UPDATE (name), TRUNCATE ON country TO app;
			REVOKE TRUNCATE ON country FROM app; REVOKE GRANT OPTION FOR UPDATE ON country FROM app; ALTER DEFAULT PRIVILEGES GRANT UPDATE, TRUNCATE ON TABLES TO app;`,
		"foreign key actions":      `ALTER TABLE visit ADD CONSTRAINT visit_code_fkey FOREIGN KEY (code) REFERENCES country (code) ON UPDATE CASCADE ON DELETE SET NULL;`,
		"column called delete":     `INSERT INTO @archive SELECT delete FROM staging; SELECT DISTINCT delete FROM staging; SELECT id, delete FROM staging;`,
		"alias called update":      `SELECT 1 AS update FROM staging; SELECT update FROM staging; SELECT update AS u FROM staging;`,
		"column settings":          `ALTER TABLE post ALTER COLUMN update SET DEFAULT now(); ALTER TABLE post ALTER update SET NOT NULL, ALTER COLUMN "update" SET STATISTICS 10;`,
		"after SEARCH and CYCLE":   `WITH RECURSIVE t AS (SELECT 1 AS id) SEARCH DEPTH FIRST BY id SET ordercol UPDATE @c SET x = 1; WITH RECURSIVE t AS (SELECT 1 AS id) CYCLE id SET is_cycle USING path DELETE FROM @c;`,
		"table called like a word": `UPDATE @"set" SET x = 1; UPDATE @only_one * SET x = 1; UPDATE @t "set" SET x = 1;`,
		"row locks":                `SELECT * FROM country FOR UPDATE; SELECT * FROM country FOR NO KEY UPDATE SKIP LOCKED; SELECT * FROM country FOR UPDATE OF country NOWAIT; LOCK TABLE country IN SHARE UPDATE EXCLUSIVE MODE;`,
		"triggers and policies": `CREATE TRIGGER t BEFORE UPDATE OF name OR DELETE ON country FOR EACH ROW EXECUTE FUNCTION f(); CREATE TRIGGER s AFTER TRUNCATE ON country EXECUTE FUNCTION f();
			CREATE POLICY p ON country FOR UPDATE TO app USING (true); CREATE POLICY q ON country FOR DELETE USING (true);`,
		"columns called like a statement": `COMMENT ON COLUMN post.copy IS 'x'; COMMENT ON COLUMN post.update IS 'x'; ALTER TABLE post ADD COLUMN copy text; ALTER TABLE post ADD COLUMN "update" timestamptz, ADD truncate boolean;
			ALTER TABLE post ADD CONSTRAINT has_copy CHECK (copy IS NOT NULL), ADD CHECK (update IS NOT NULL); ALTER TABLE post ALTER COLUMN update TYPE date; SELECT is_delete FROM post; INSERT INTO @post (update, copy) VALUES (now(), 'x');`,
		"quoted identifier containing keywords": `SELECT "UPDATE country", "x"";DELETE FROM hi", "; TRUNCATE x" FROM y;`,
		"keyword inside another identifier":     `ALTER TABLE a RENAME COLUMN last_update TO changed; SELECT a$delete FROM dest; SELECT 1 AS n; étruncate x;`,
	} {
		t.Run(name, func(t *testing.T) {
			sql := strings.ReplaceAll(marked, "@", "")
			want := strings.ReplaceAll(marked, "@", `"pgschema_tmp_1".`)
			if got := qualifyWriteTargets(sql, "public", "pgschema_tmp_1"); got != want {
				t.Errorf("qualifyWriteTargets(%q)\n got: %s\nwant: %s", sql, got, want)
			}
		})
	}

	// A name with the managed schema that stripSchemaQualifications left
	// qualified names a table of the temporary schema.
	const sql = `DELETE FROM public /* x */ . country; UPDATE ONLY PUBLIC -- x
		. country SET x = 1; TRUNCATE "public" /* x */ . a, b, public /* y */ . c;`
	const want = `DELETE FROM "pgschema_tmp_1" /* x */ . country; UPDATE ONLY "pgschema_tmp_1" -- x
		. country SET x = 1; TRUNCATE "pgschema_tmp_1" /* x */ . a, "pgschema_tmp_1".b, "pgschema_tmp_1" /* y */ . c;`
	if got := qualifyWriteTargets(sql, "public", "pgschema_tmp_1"); got != want {
		t.Errorf("managed schema separated by comments\n got: %s\nwant: %s", got, want)
	}
}

// A dollar-quote tag may hold any byte >= 0x80 (dolq_start and dolq_cont in
// scan.l), so $é$...$é$ is a string. Read as code, its contents were rewritten,
// and a quote inside it turned the strings after it into code.
func TestSplitDollarQuotedSegments_NonASCIITag(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		segments []dollarQuotedSegment
		stripped string // stripSchemaQualifications(sql, "public")
	}{
		{
			name: "tag of one non-ASCII letter",
			sql:  "INSERT INTO public.note VALUES (1, $é$see public.country$é$);",
			segments: []dollarQuotedSegment{
				{text: "INSERT INTO public.note VALUES (1, ", quoted: false},
				{text: "$é$see public.country$é$", quoted: true},
				{text: ");", quoted: false},
			},
			stripped: "INSERT INTO note VALUES (1, $é$see public.country$é$);",
		},
		{
			name: "tag that starts and ends with a non-ASCII letter",
			sql:  `SELECT $été$SELECT * FROM "public"."country"$été$, public.f();`,
			segments: []dollarQuotedSegment{
				{text: "SELECT ", quoted: false},
				{text: `$été$SELECT * FROM "public"."country"$été$`, quoted: true},
				{text: ", public.f();", quoted: false},
			},
			stripped: `SELECT $été$SELECT * FROM "public"."country"$été$, f();`,
		},
		{
			name: "non-ASCII letter after an ASCII one, then digits",
			sql:  "SELECT $aé1$public.x$aé1$;",
			segments: []dollarQuotedSegment{
				{text: "SELECT ", quoted: false},
				{text: "$aé1$public.x$aé1$", quoted: true},
				{text: ";", quoted: false},
			},
			stripped: "SELECT $aé1$public.x$aé1$;",
		},
		{
			name: "a quote inside the block leaves later strings alone",
			sql:  "COMMENT ON TABLE public.country IS $é$it's$é$; INSERT INTO public.note VALUES (2, 'see public.country');",
			segments: []dollarQuotedSegment{
				{text: "COMMENT ON TABLE public.country IS ", quoted: false},
				{text: "$é$it's$é$", quoted: true},
				{text: "; INSERT INTO public.note VALUES (2, 'see public.country');", quoted: false},
			},
			stripped: "COMMENT ON TABLE country IS $é$it's$é$; INSERT INTO note VALUES (2, 'see public.country');",
		},
		{
			name: "a byte that is not valid UTF-8",
			sql:  "SELECT $\xff$public.x$\xff$, public.f();",
			segments: []dollarQuotedSegment{
				{text: "SELECT ", quoted: false},
				{text: "$\xff$public.x$\xff$", quoted: true},
				{text: ", public.f();", quoted: false},
			},
			stripped: "SELECT $\xff$public.x$\xff$, f();",
		},
		{
			name: "a $ that continues a non-ASCII identifier opens nothing",
			sql:  "SELECT é$$ FROM public.t; SELECT 'public.x';",
			segments: []dollarQuotedSegment{
				{text: "SELECT é$$ FROM public.t; SELECT 'public.x';", quoted: false},
			},
			stripped: "SELECT é$$ FROM t; SELECT 'public.x';",
		},
		{
			name: "a tag may not start with a digit",
			sql:  "SELECT $1é$ FROM public.t;",
			segments: []dollarQuotedSegment{
				{text: "SELECT $1é$ FROM public.t;", quoted: false},
			},
			stripped: "SELECT $1é$ FROM t;",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := splitDollarQuotedSegments(tt.sql); !reflect.DeepEqual(got, tt.segments) {
				t.Errorf("segments:\n got %+v\nwant %+v", got, tt.segments)
			}
			if got := stripSchemaQualifications(tt.sql, "public"); got != tt.stripped {
				t.Errorf("stripped:\n got %q\nwant %q", got, tt.stripped)
			}
		})
	}
}
