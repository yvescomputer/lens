package lql

// Reference is a compact description of the language for agents. The full version is
// docs/site/query-language.md. Tests run every example and check that all functions and
// operators are listed.
const Reference = `# LQL (Kusto dialect)
A query is a dataset and operators joined with |. The time range is a request parameter (default: last hour); do not repeat it in the query.

Fields: _time _id level service message trace_id span_id, plus any attribute by path: http.status, items[0].sku, ['odd key'].x. Missing fields are null. No casts needed: http.status >= 500 also matches "500". Levels: trace debug info warn error fatal; level >= "warn" follows severity.

Operators:
where COND | search "text" (any field) | extend N = EXPR | project A, N = EXPR | project-away A | project-keep A | project-rename NEW = OLD
summarize N = AGG, ... by A, bin(_time, 5m) | count | distinct A, B | sort by A desc | top 10 by A | take 20
parse message with * "user=" user:string " took " ms:long *
Without sort, events come newest first and groups by time or by the first aggregate. filter = where, limit = take, order = sort.

Conditions: == != < <= > >= and or not() =~ !~ (ignore case) in ("a","b") !in in~ between (a .. b) has (whole word) has_any (...) has_all (...) contains startswith endswith (ignore case; add _cs for exact, ! to negate) matches regex "RE2"
isnull(x) isnotnull(x) isempty(x) isnotempty(x). != and other negations are true for missing fields.

Aggregates: count() countif(c) sum avg min max stdev dcount(x) sumif(x,c) avgif(x,c) dcountif(x,c) percentile(x,95) percentiles(x,50,95,99) make_set(x) make_list(x) topk(x,5) take_any(x) arg_max(_time, a, b or *) arg_min rate() (per second). They combine: 100.0 * countif(level == "error") / count()

Functions: bin(x,w) bin_auto(_time) ago(1h) now() datetime(2026-01-31T12:00:00Z) format_datetime(t,"yyyy-MM-dd HH:mm") startofhour startofday startofweek startofmonth hour dayofweek
tolower toupper strlen trim substring(s,start,len) strcat split(s,",") replace_string replace_regex extract("re(group)",1,s) url_host hash
iff(c,a,b) case(c1,a,c2,b,default) coalesce tostring toint tolong toreal todouble tobool todatetime todynamic parse_json
round(x,2) abs floor ceiling log log2 log10 exp sqrt pow array_length
Durations: 500ms 30s 5m 1h 7d. / is always exact division. Comments start with //. There are no joins, unions or let.

Examples:
['web'] | where level == "error" | take 20
['web'] | where http.status >= 500 and http.path startswith "/api" | summarize count() by http.path | top 10 by count_
['web'] | summarize errors = countif(level == "error"), total = count() by bin(_time, 5m)
['web'] | summarize percentiles(duration_ms, 50, 95, 99) by service
['web'] | search "timeout" | summarize count(), last = arg_max(_time, message) by service
['web'] | extend slow = duration_ms > 1000 | summarize pct_slow = 100.0 * countif(slow) / count() by http.path | sort by pct_slow desc
['web'] | where isnotnull(user_id) | summarize users = dcount(user_id) by startofday(_time)
['web'] | parse message with "job " job:string " " id:long " " * | summarize count() by job
['web'] | where message matches regex "conn(ection)? reset" | project _time, service, message, error.type
['web'] | where trace_id == "4bf92f3577b34da6a3ce929d0e0e4736" | sort by _time asc
`
