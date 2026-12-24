
## 5. Watch it

The person allowed you to create a monitor and a dashboard. Use fields that actually arrive in the logs.

A monitor that emails the person when errors come in. `me` uses their email address. Choose a threshold that a normal day does not reach:

```sh
. ./.lens.env && curl -fsS "$LENS_URL/v1/monitors" -H "Authorization: Bearer $LENS_AGENT_TOKEN" -H 'Content-Type: application/json' --data-binary @- <<'JSON'
{"name":"my-app errors","query":"['my-app'] | where level in ('error', 'fatal') | count","op":">","threshold":5,"window":"5m","interval":"1m","notify":{"emails":["me"]}}
JSON
```

A dashboard with three to five panels that answer: is it up, is it slow, what fails.

```sh
. ./.lens.env && curl -fsS "$LENS_URL/v1/dashboards" -H "Authorization: Bearer $LENS_AGENT_TOKEN" -H 'Content-Type: application/json' --data-binary @- <<'JSON'
{"name":"my-app","range":"24h","panels":[
  {"title":"Events by level","viz":"area","w":8,"h":4,"query":"['my-app'] | summarize count() by bin_auto(_time), level"},
  {"title":"Errors","viz":"stat","w":4,"h":4,"query":"['my-app'] | where level in ('error', 'fatal') | count"},
  {"title":"Duration","viz":"line","w":12,"h":4,"query":"['my-app'] | where isnotnull(duration_ms) | summarize p50 = percentile(duration_ms, 50), p95 = percentile(duration_ms, 95) by bin_auto(_time)"},
  {"title":"Latest errors","viz":"logs","w":12,"h":5,"query":"['my-app'] | where level in ('error', 'fatal') | sort by _time desc | take 50"}
]}
JSON
```

`viz` is `line`, `area`, `bar`, `stat`, `table` or `logs`. A row has 12 columns.

Report the step `watch` with what you made and why this threshold.
