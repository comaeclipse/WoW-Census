const headers = {
  "Content-Type": "text/html; charset=utf-8",
  "Cache-Control": "private, no-store",
  "Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'",
  "Referrer-Policy": "no-referrer",
  "X-Content-Type-Options": "nosniff",
  "X-Robots-Tag": "noindex, nofollow",
};

const escape = value => String(value ?? "—").replace(/[&<>"']/g, char => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
})[char]);

const clock = new Intl.DateTimeFormat("en-US", {
  timeZone: "America/Chicago", month: "short", day: "numeric",
  hour: "numeric", minute: "2-digit", timeZoneName: "short",
});
const date = value => value == null ? "—" : clock.format(value);

async function authorized(request, password) {
  if (!password) return false;
  const encoder = new TextEncoder();
  const [actual, expected] = await Promise.all([
    crypto.subtle.digest("SHA-256", encoder.encode(request.headers.get("Authorization") ?? "")),
    crypto.subtle.digest("SHA-256", encoder.encode("Basic " + btoa("wowcensus:" + password))),
  ]);
  const first = new Uint8Array(actual);
  const second = new Uint8Array(expected);
  let difference = 0;
  for (let i = 0; i < first.length; i++) difference |= first[i] ^ second[i];
  return difference === 0;
}

export async function showDashboard(request, env) {
  const url = new URL(request.url);
  if (!env.EU_WORKER || url.pathname !== "/" || request.method !== "GET") {
    return new Response("Not found", {status: 404, headers});
  }
  if (!await authorized(request, env.DASHBOARD_PASSWORD)) {
    return new Response("Sign in to view WoWCensus query logs.", {
      status: 401, headers: {...headers, "WWW-Authenticate": 'Basic realm="WoWCensus activity"'},
    });
  }
  const region = url.searchParams.get("region") ?? "all";
  const runs = (await env.DB.prepare("SELECT finished FROM production_runs ORDER BY finished DESC LIMIT 96").all()).results;
  const selected = runs.find(run => String(run.finished) === url.searchParams.get("run")) ?? runs[0];
  const result = selected
    ? await env.DB.prepare("SELECT results FROM production_runs WHERE finished=?").bind(selected.finished).first()
    : null;
  const rows = result ? JSON.parse(result.results) : [];
  const counts = new Map();
  for (const row of rows) {
    const group = counts.get(row.edition) ?? {checked: 0, refreshed: 0};
    group.checked++;
    if (row.status === 200) group.refreshed++;
    counts.set(row.edition, group);
  }
  const editions = [...counts].sort(([a], [b]) => a.localeCompare(b)).map(([name, count]) =>
    `<section class="card"><h2>${escape(name)}</h2><dl><div><dt>Checked</dt><dd>${count.checked}</dd></div>
    <div><dt>Refreshed</dt><dd>${count.refreshed}</dd></div></dl></section>`).join("");
  const query = (code, run = url.searchParams.get("run")) =>
    "?region=" + encodeURIComponent(code) + (run ? "&amp;run=" + encodeURIComponent(run) : "");
  const regions = [["all","All regions"],["us","US"],["eu","EU"],["kr","KR"],["tw","TW"]]
    .map(([code,label]) => `<a href="${query(code)}"${region === code ? ' aria-current="page"' : ""}>${label}</a>`).join("");
  const queries = rows.filter(row => region === "all" || row.region === region).map(row => {
    const details = Object.entries(row.endpoints ?? {}).map(([name, result]) =>
      `${escape(name)} ${escape(result?.status ?? result)}`).join(" · ");
    return `<tr><td>${escape(row.edition)}</td><td>${escape(row.region?.toUpperCase())}</td>
      <td>${escape(row.realm || row.ruleset || "Region-wide profile")}</td><td>${escape(row.name)}${row.discovery === "Raider.IO" ? ' · <a href="https://raider.io/">Raider.IO</a>' : row.discovery ? " · " + escape(row.discovery) : ""}</td>
      <td>${escape(row.status)}</td><td>${row.status === 200 ? "Profile refreshed" : row.status === 404 ? "Profile unavailable" : "Refresh failed"}</td>
      <td>${details || "—"}</td></tr>`;
  }).join("");
  const history = runs.map(run => `<a href="${query(region, run.finished)}"${run === selected ? ' aria-current="true"' : ""}>${date(run.finished)}</a>`).join("");
  return new Response(`<!doctype html><html lang="en"><head><meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    ${url.searchParams.has("run") ? "" : '<meta http-equiv="refresh" content="60">'}
    <title>Character refresh activity | WoWCensus</title>
    <style>
      :root{color-scheme:dark;--background:#0e1720;--surface:#15232e;--line:#304350;--text:#eef4f8;--muted:#aac0ce;--accent:#80e1c7}
      *{box-sizing:border-box} body{margin:0;background:var(--background);color:var(--text);font:15px/1.55 system-ui,sans-serif}
      main{max-width:1140px;margin:auto;padding:2.5rem clamp(1rem,4vw,3rem)}
      h1{font-size:clamp(1.9rem,5vw,3rem);margin:0;letter-spacing:-.04em} h2{margin:0;font-size:1.25rem}
      p{margin:.25rem 0 .8rem;color:var(--muted)} a{color:var(--accent)} a:focus-visible{outline:2px solid var(--accent);outline-offset:4px}
      .grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,155px),1fr));gap:1rem;margin:1.6rem 0}
      .card,.panel{border:1px solid var(--line);border-radius:12px;background:var(--surface);padding:1.2rem}
      dl{margin:1.05rem 0;display:grid;grid-template-columns:1fr 1fr;gap:.7rem} dt{color:var(--muted)} dd{font-size:1.4rem;margin:0;font-weight:650}
      nav{display:flex;flex-wrap:wrap;gap:.6rem;margin-bottom:1rem} nav a{border:1px solid var(--line);padding:.4rem .9rem;border-radius:7px;text-decoration:none}
      nav a[aria-current]{background:var(--accent);color:#092820}.panel{margin-bottom:1rem}.scroll{overflow:auto}
      table{width:100%;border-collapse:collapse;white-space:nowrap;font-variant-numeric:tabular-nums}
      th,td{text-align:left;padding:.63rem .75rem;border-bottom:1px solid var(--line)} th{font-size:.83rem;color:var(--muted)}
      tbody tr:last-child td{border:0} a[aria-current=true]{font-weight:760}
    </style></head><body><main><header><h1>Character refresh activity</h1>
    <p>WoWCensus · Production Armory rotation · Times shown in Central</p></header>
    <div class="grid">${editions}</div>
    <nav aria-label="Region">${regions}</nav>
    <section class="panel"><h2>Character queries</h2><p>${selected ? date(selected.finished) + " · " + rows.length + " characters checked" : "Waiting for the first production report"}</p>
    <div class="scroll"><table><thead><tr><th>Edition</th><th>Region</th><th>Realm or ruleset</th><th>Character</th><th>HTTP</th><th>Result</th><th>Armory endpoints</th></tr></thead>
    <tbody>${queries || '<tr><td colspan="7">No results for this region in this run.</td></tr>'}</tbody></table></div></section>
    <section class="panel"><h2>Recent runs</h2><p>Select a run to inspect the character queries.</p>
    <nav class="runs" aria-label="Recent runs">${history || "No runs yet"}</nav></section>
    </main></body></html>`, {headers});
}
