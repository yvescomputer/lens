package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

// semanticEvents mixes types, spellings and shapes on purpose.
func semanticEvents() []core.Event {
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	return []core.Event{
		{ID: "a", Time: at(0), Level: "info", Service: "web", Message: "GET /api/users 200", TraceID: "t1", SpanID: "s1",
			Attrs: map[string]any{"http": map[string]any{"status": 200, "path": "/api/users", "method": "GET"}, "duration_ms": 12.5, "user": "ann", "tags": []any{"x", "y"}, "ok": true, "mixed": 5}},
		{ID: "b", Time: at(10), Level: "error", Service: "web", Message: "GET /api/orders 500: Connection reset", TraceID: "t1",
			Attrs: map[string]any{"http": map[string]any{"status": 500, "path": "/api/orders", "method": "GET"}, "duration_ms": 1500, "user": "bob", "tags": []any{"y"}, "ok": false, "mixed": "5"}},
		{ID: "c", Time: at(70), Level: "warn", Service: "api", Message: "slow query took 99ms",
			Attrs: map[string]any{"http.status": "503", "duration_ms": "99", "job.name": "sync", "mixed": "text", "big": int64(9007199254740993)}},
		{ID: "d", Time: at(80), Level: "fatal", Service: "api", Message: "it's \"over\" 100% done\nsecond line",
			Attrs: map[string]any{"big": int64(9007199254740992), "odd key": map[string]any{"a.b": 1, "quote'\"\\": "q"}, "items": []any{map[string]any{"sku": "S1", "qty": 2}, map[string]any{"sku": "S2"}}, "mixed": true, "url": "https://user@Example.com:8080/x?y=1"}},
		{ID: "e", Time: at(3600), Message: "no level", Attrs: map[string]any{"payload": `{"a":{"b":[1,2]}}`, "empty": "", "none": nil, "neg": -3, "tiny": 0.0000001, "mixed": 2.5}},
	}
}

var semanticQueries = []struct{ q, want string }{
	// comparisons without casts
	{`web | where http.status >= 500 | project _id`, `[["c"],["b"]]`},
	{`web | where http.status == 500 | project _id`, `[["b"]]`},
	{`web | where http.status == "500" | project _id`, `[["b"]]`},
	{`web | where 500 <= http.status | project _id`, `[["c"],["b"]]`},
	{`web | where attrs.http.status == 200 | project _id`, `[["a"]]`},
	{`web | where duration_ms > 50 | project _id`, `[["c"],["b"]]`},
	{`web | where duration_ms between (12 .. 99) | project _id`, `[["c"],["a"]]`},
	{`web | where mixed == 5 | project _id`, `[["b"],["a"]]`},
	{`web | where mixed == "5" | project _id`, `[["b"],["a"]]`},
	{`web | where mixed == "text" or mixed == true | project _id`, `[["d"],["c"]]`},
	{`web | where mixed > 3 | project _id, mixed`, `[["b","5"],["a",5]]`},
	{`web | where big == 9007199254740993 | project _id, big`, `[["c",9007199254740993]]`},
	{`web | where ok | project _id`, `[["a"]]`},
	{`web | where ok == false | project _id`, `[["b"]]`},
	{`web | where ok == 1 or _id == "zz" | project _id`, `[["a"]]`},
	{`web | extend id = "1_000" | where _id == "a" | project toint(id), toreal("5_0"), toint("50")`, `[[null,null,50]]`},
	{`web | where not(ok) | project _id`, `[["e"],["d"],["c"],["b"]]`},
	{`web | where not ok and level == "warn" | project _id`, `[["c"]]`},
	{`web | where level != "error" | project _id`, `[["e"],["d"],["c"],["a"]]`},
	{`web | where user != "ann" | project _id`, `[["e"],["d"],["c"],["b"]]`},
	{`web | where user == null | project _id`, `[["e"],["d"],["c"]]`},
	{`web | where user != null | project _id`, `[["b"],["a"]]`},
	{`web | where level == "ERROR" or level == "critical" | project _id`, `[["d"],["b"]]`},
	{`web | where level >= "warning" | project _id`, `[["d"],["c"],["b"]]`},
	{`web | where level < "warn" | project _id`, `[["a"]]`},
	{`web | where user < "b" | project _id`, `[["a"]]`},
	// text
	{`web | where message contains "connection RESET" | project _id`, `[["b"]]`},
	{`web | where message !contains "get" | project _id`, `[["e"],["d"],["c"]]`},
	{`web | where user !contains "a" | project _id`, `[["e"],["d"],["c"],["b"]]`},
	{`web | where message contains_cs "get" | count`, `[[0]]`},
	{`web | where message has "order" | count`, `[[0]]`},
	{`web | where message has "ORDERS" | count`, `[[1]]`},
	{`web | where message has "/api" | count`, `[[2]]`},
	{`web | where message has_any ("slow", "level") | project _id`, `[["e"],["c"]]`},
	{`web | where message has_all ("get", "500") | project _id`, `[["b"]]`},
	{`web | where http.path startswith "/API" and http.path endswith "s" | count`, `[[2]]`},
	{`web | where http.path !startswith "/api/u" | project _id`, `[["e"],["d"],["c"],["b"]]`},
	{`web | where message matches regex "took \\d+ms$" | project _id`, `[["c"]]`},
	{`web | where message matches regex "took \d+ms" | project _id`, `[["c"]]`},
	{`web | where user =~ "ANN" | project _id`, `[["a"]]`},
	{`web | where user !~ "ANN" | count`, `[[4]]`},
	{`web | where message == "it's \"over\" 100% done\nsecond line" | project _id`, `[["d"]]`},
	{`web | where user in ("ann", "zoe") | project _id`, `[["a"]]`},
	{`web | where user in~ ("ANN") | project _id`, `[["a"]]`},
	{`web | where user !in ("ann") | count`, `[[4]]`},
	{`web | where http.status in (200, "503") | project _id`, `[["c"],["a"]]`},
	{`web | where level in ("ERROR", "warning") | project _id`, `[["c"],["b"]]`},
	{`web | where tags contains "x" | project _id`, `[["a"]]`},
	{`web | search "s2" | project _id`, `[["d"]]`},
	{`web | search "connection" or "sync" | project _id`, `[["c"],["b"]]`},
	{`web | search "get" and "bob" | project _id`, `[["b"]]`},
	{`web | search "1500" | project _id`, `[["b"]]`},
	{`web | search "status"`, `[]`},
	// paths
	{`web | where _id == "d" | project ['odd key']['a.b'], items[0].sku, items[1]['sku'], items[5].sku, odd = ['odd key.a.b']`, `[[1,"S1","S2",null,1]]`},
	{`web | where _id == "d" | project ['odd key']['quote\'"\\']`, `[["q"]]`},
	{`web | where isnotnull(http) | project _id, http`, `[["c",{"status":"503"}],["b",{"method":"GET","path":"/api/orders","status":500}],["a",{"method":"GET","path":"/api/users","status":200}]]`},
	{`web | where _id == "e" | extend p = parse_json(payload) | project p.a.b[1], p.a, x = p.nope`, `[[2,{"b":[1,2]},null]]`},
	{`web | where _id == "d" | project attrs`, `[[{"big":9007199254740992,"items":[{"qty":2,"sku":"S1"},{"sku":"S2"}],"mixed":true,"odd key":{"a.b":1,"quote'\"\\":"q"},"url":"https://user@Example.com:8080/x?y=1"}]]`},
	{`web | where _id == "c" | project-away duration_ms, mixed, big | project attrs`, `[[{"big":9007199254740993,"duration_ms":"99","http.status":"503","job.name":"sync","mixed":"text"}]]`},
	{`web | where _id == "e" | project tiny, neg, tostring(tiny), empty, none`, `[[1e-7,-3,"1e-7","",null]]`},
	{`web | where isempty(empty) and isnotempty(payload) | project _id`, `[["e"]]`},
	// aggregates
	{`web | summarize count(), countif(level == "error"), dcount(user), sum(duration_ms) by service | sort by service asc`, `[["api",2,0,0,99],["web",2,1,2,1512.5],[null,1,0,0,null]]`},
	{`web | summarize n = count() by bin(_time, 1m)`, `[["2026-12-01T10:00:00Z",2],["2026-12-01T10:01:00Z",2],["2026-12-01T11:00:00Z",1]]`},
	{`web | summarize min(duration_ms), max(duration_ms), avg(duration_ms), percentile(duration_ms, 50)`, `[[12.5,1500,537.1666666666666,99]]`},
	{`web | summarize min(_time), max(message)`, `[["2026-12-01T10:00:00Z","slow query took 99ms"]]`},
	{`web | summarize pct = round(100.0 * countif(level == "error") / count(), 1)`, `[[20]]`},
	{`web | summarize make_set(service), make_list(user), topk(http.method, 1)`, `[[["api","web"],["ann","bob"],[{"count":2,"value":"GET"}]]]`},
	{`web | sort by _time desc | summarize make_list(user, 1)`, `[[["bob"]]]`},
	{`web | summarize arg_max(_time, _id, user) by service | sort by service asc`, `[["api","2026-12-01T10:01:20Z","d",null],["web","2026-12-01T10:00:10Z","b","bob"],[null,"2026-12-01T11:00:00Z","e",null]]`},
	{`web | summarize arg_max(duration_ms, _id), arg_min(duration_ms, _id)`, `[[1500,"b",12.5,"a"]]`},
	{`web | where service == "web" | summarize arg_min(duration_ms, *) | project _id, attrs.user, http.status, level, http["path"]`, `[["a","ann",200,"info","/api/users"]]`},
	{`web | summarize (p50, p100) = percentiles(duration_ms, 50, 100), stdev(neg)`, `[[99,1500,null]]`},
	{`web | summarize sumif(duration_ms, level == "error"), avgif(duration_ms, level == "info"), dcountif(user, ok)`, `[[1500,12.5,1]]`},
	{`web | where service == "web" | summarize r = rate() by bin(_time, 10s)`, `[["2026-12-01T10:00:00Z",0.1],["2026-12-01T10:00:10Z",0.1]]`},
	{`web | where mixed != "5" | summarize count() by mixed | sort by mixed asc`, `[[2.5,1],["text",1],[true,1]]`},
	{`web | summarize n = count() by mixed | summarize count(), sum(n)`, `[[5,5]]`},
	{`web | summarize count() by http.status | sort by http.status desc`, `[["503",1],[500,1],[200,1],[null,2]]`},
	{`web | distinct service | sort by service asc`, `[["api"],["web"],[null]]`},
	{`web | count`, `[[5]]`},
	{`web | where user == "nobody" | summarize count(), avg(duration_ms)`, `[[0,null]]`},
	// scalars
	{`web | where _id == "a" | project strcat(user, "-", http.status, nope), strlen(message), substring(message, 4, 4), toupper(user)`, `[["ann-200",18,"/api","ANN"]]`},
	{`web | where _id == "a" | project split(http.path, "/")[2], split(http.path, "/", 1), replace_string(http.path, "/", "."), extract("/api/(\w+)", 1, http.path)`, `[["users","api",".api.users","users"]]`},
	{`web | where _id == "d" | project url_host(url), array_length(items), array_length(mixed)`, `[["example.com",2,null]]`},
	{`web | where _id == "a" | project iff(duration_ms > 10, "slow", "fast"), case(http.status >= 500, 1, http.status >= 400, 2, 3), coalesce(nope, user)`, `[["slow",3,"ann"]]`},
	{`web | where _id == "a" | project 7 / 2, 7 % 4, 2 + 3 * 4, -duration_ms, 1 / 0, round(2.345, 2), floor(-1.5), ceiling(1.2), abs(-4), pow(2, 3), sqrt(9), log10(100)`, `[[3.5,3,14,-12.5,null,2.35,-2,2,4,8,3,2]]`},
	{`web | where _id == "b" | project toint("42"), toint("4.9"), toreal("x"), tobool("TRUE"), tostring(duration_ms), tolong(duration_ms)`, `[[42,4,null,true,"1500",1500]]`},
	{`web | where _id == "c" | project hour(_time), dayofweek(_time), startofday(_time), startofhour(_time), format_datetime(_time, "yyyy-MM-dd HH:mm:ss"), startofweek(_time), startofmonth(_time)`, `[[10,2,"2026-12-01T00:00:00Z","2026-12-01T10:00:00Z","2026-12-01 10:01:10","2026-11-29T00:00:00Z","2026-12-01T00:00:00Z"]]`},
	{`web | where _id == "c" | project _time - datetime(2026-12-01T10:00:00Z), _time + 5m, (_time - datetime(2026-12-01)) / 1h, 2 * 30s`, `[["1m10s","2026-12-01T10:06:10Z",10.019444444444444,"1m0s"]]`},
	{`web | where _time > datetime(2026-12-01T10:01:15Z) and _time < "2026-12-01T10:30:00Z" | project _id`, `[["d"]]`},
	{`web | where todatetime("2026-12-01T12:00:00+02:00") == datetime(2026-12-01T10:00:00Z) | count`, `[[5]]`},
	{`web | where _id == "a" | project bin(duration_ms, 5), bin(17, 5), hash("a") == hash("a"), hash("a", 10) < 10`, `[[10,15,true,true]]`},
	// pipeline
	{`web | extend ms = duration_ms * 2 | where ms > 100 | project ms`, `[[198],[3000]]`},
	{`web | extend a = 1, b = 2 | extend c = a + b | project c | take 1`, `[[3]]`},
	{`web | extend user = toupper(user) | where user == "ANN" | project user`, `[["ANN"]]`},
	{`web | project-rename who = user | where who == "bob" | project who`, `[["bob"]]`},
	{`web | top 2 by duration_ms | project _id`, `[["b"],["c"]]`},
	{`web | top 2 by duration_ms asc | project _id`, `[["a"],["c"]]`},
	{`web | take 2 | project _id`, `[["e"],["d"]]`},
	{`web | sort by service asc, _time asc | project _id | take 3`, `[["c"],["d"],["a"]]`},
	{`web | parse message with "GET " path:string " " code:long * | where isnotnull(code) | project path, code`, `[["/api/orders",500],["/api/users",200]]`},
	{`web | parse message with * "GET " path * | where isnotempty(path) | project path`, `[["/api/orders"],["/api/users"]]`},
	{`web | parse message with verb " " path " " rest | where _id == "a" | project verb, path, rest`, `[["GET","/api/users","200"]]`},
	{`web | parse message with * "took " ms:long "ms" | project ms | where ms > 0`, `[[99]]`},
	{`web | summarize n = count() by service | where n > 1 | summarize sum(n)`, `[[4]]`},
	{`web | summarize n = count() by http.status | extend s = http.status | where s == 500 | project s, n`, `[[500,1]]`},
	{`web | project-keep _id, user | take 1 | project user, _id`, `[[null,"e"]]`},
}

func rowsJSON(t testing.TB, rows [][]any) string {
	t.Helper()
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	// Compare as plain JSON, without HTML escapes.
	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(b))
}

// TestSemantics runs every query on the hot buffer, on one segment, on a mix of both and on
// a compacted segment. The answers must be the same everywhere.
func TestSemantics(t *testing.T) {
	stages := map[string]func(t *testing.T, e *Engine){
		"hot":     func(t *testing.T, e *Engine) { e.mustAppend(t, web, semanticEvents()...) },
		"segment": func(t *testing.T, e *Engine) { e.mustAppend(t, web, semanticEvents()...); e.flushNow(t, web) },
		"mixed": func(t *testing.T, e *Engine) {
			for i, ev := range semanticEvents() {
				e.mustAppend(t, web, ev)
				if i%2 == 0 {
					e.flushNow(t, web)
				}
			}
		},
		"compacted": func(t *testing.T, e *Engine) {
			for _, ev := range semanticEvents() {
				e.mustAppend(t, web, ev)
				e.flushNow(t, web)
			}
			d := e.datasets[web.ID]
			if ok, err := e.compact(context.Background(), d, t0.AddDate(0, 0, 9)); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if len(d.segs) != 1 {
				t.Fatalf("%d segments", len(d.segs))
			}
		},
	}
	for name, prepare := range stages {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := openTest(t, t.TempDir())
			e.mustAppend(t, other, core.Event{ID: "secret", Time: t0, Message: "other org", Attrs: map[string]any{"user": "ann"}})
			prepare(t, e)
			for _, c := range semanticQueries {
				r, err := e.query(web, c.q, 0)
				if err != nil {
					var ce *core.Error
					errors.As(err, &ce)
					t.Errorf("%s\n%v %+v", c.q, err, ce)
					continue
				}
				if got := rowsJSON(t, r.Rows); got != c.want && c.want != "" {
					t.Errorf("%s\n got %s\nwant %s", c.q, got, c.want)
				}
				if len(r.Rows) > 0 && len(r.Rows[0]) != len(r.Columns) {
					t.Errorf("%s: %d cells for %d columns", c.q, len(r.Rows[0]), len(r.Columns))
				}
			}
		})
	}
}

func TestResultTypes(t *testing.T) {
	e := openTest(t, t.TempDir())
	e.mustAppend(t, web, semanticEvents()...)
	r, err := e.query(web, `web | project _time, user, ok, neg, tiny, http.status, a = _time - _time, b = 1.5, c = null, tags`, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range r.Columns {
		got = append(got, c.Name+":"+c.Type)
	}
	if s := strings.Join(got, " "); s != "_time:datetime user:string ok:bool neg:long tiny:real http.status:dynamic a:timespan b:real c:dynamic tags:dynamic" {
		t.Error(s)
	}
	r, err = e.query(web, `web | where usr == "x"`, 0)
	if err != nil || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "`user`") {
		t.Error(r, err)
	}
	r, err = e.query(web, `web | take 3`, 2)
	if err != nil || !r.Truncated || len(r.Rows) != 2 {
		t.Error("truncation", r, err)
	}
	if r, err = e.query(web, `web | take 2`, 2); err != nil || r.Truncated {
		t.Error("take 2 with limit 2 is complete", err)
	}
	fmt.Fprint(t.Output(), r.Columns)
}
