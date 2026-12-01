let token;
let expiration = 0;

export async function internal(request, env) {
  const wanted = "Bearer " + env.ARMORY_WORKER_KEY;
  const actual = request.headers.get("Authorization") ?? "";
  let mismatch = actual.length ^ wanted.length;
  for (let i = 0; i < wanted.length; i++) mismatch |= (actual.charCodeAt(i) || 0) ^ wanted.charCodeAt(i);
  if (request.method !== "POST" || !env.ARMORY_WORKER_KEY || mismatch) {
    return new Response(null, {status: 401});
  }
  const path = new URL(request.url).pathname;
  const raw = await request.text();
  if (raw.length > 300_000) return new Response(null, {status: 413});
  if (path === "/internal/armory-runs" && env.EU_WORKER) {
    let rows;
    try { rows = JSON.parse(raw); } catch { return new Response(null, {status: 400}); }
    if (!Array.isArray(rows) || rows.length < 1 || rows.length > 1000) return new Response(null, {status: 400});
    const now = Date.now();
    await env.DB.batch([
      env.DB.prepare("INSERT INTO production_runs(finished, results) VALUES (?, ?)").bind(now, raw),
      env.DB.prepare("DELETE FROM production_runs WHERE finished < ?").bind(now - 7 * 86400000),
    ]);
    return new Response(null, {status: 204});
  }
  if (path !== "/internal/profile") return new Response(null, {status: 404});
  let url;
  try { url = new URL(JSON.parse(raw).url); } catch { return new Response(null, {status: 400}); }
  const region = url.hostname.split(".")[0];
  const namespace = url.searchParams.get("namespace");
  const prefix = namespace?.slice(0, -3);
  const segments = prefix === "profile-forever" ? 1 : 2;
  const parts = url.pathname.split("/").slice(4);
  if (!["us", "eu"].includes(region) || url.origin !== `https://${region}.api.blizzard.com` ||
      url.username || url.password || namespace !== `${prefix}-${region}` ||
      !["profile", "profile-forever", "profile-classic", "profile-classicann", "profile-classic1x"].includes(prefix) ||
      !url.pathname.startsWith("/profile/wow/character/") ||
      !parts.slice(0, segments).every(part => /^(?:[a-z0-9_'~-]|%[A-F0-9]{2})+$/i.test(part) &&
        !/%(?:2f|5c|25|2e)/i.test(part)) ||
      !(parts.length === segments || (parts.length === segments + 1 &&
        ["equipment", "specializations", "character-media", "professions"].includes(parts.at(-1))))) {
    return new Response(null, {status: 400});
  }
  if (region === "eu" && env.EU_WORKER) {
    return env.EU_WORKER.fetch(new Request(request.url, {
      method: "POST", headers: {Authorization: actual}, body: raw,
    }));
  }
  if (region !== env.REGION) return new Response(null, {status: 400});
  let phase = "oauth";
  try {
    if (!token || Date.now() >= expiration) {
      const reply = await fetch("https://oauth.battle.net/token", {
        method: "POST", redirect: "manual", signal: AbortSignal.timeout(12000),
        headers: {Authorization: "Basic " + btoa(env.BLIZZARD_CLIENT_ID + ":" + env.BLIZZARD_CLIENT_SECRET),
          "Content-Type": "application/x-www-form-urlencoded"},
        body: "grant_type=client_credentials",
      });
      if (!reply.ok) return Response.json({status: reply.status, body: null});
      const data = await reply.json();
      token = data.access_token;
      expiration = Date.now() + Math.max(0, (data.expires_in ?? 600) - 120) * 1000;
    }
    phase = "profile";
    const response = await fetch(`${url.origin}${url.pathname}?namespace=${namespace}&locale=en_US`, {
      headers: {Authorization: "Bearer " + token}, redirect: "manual", signal: AbortSignal.timeout(22000),
    });
    if (response.status === 401) token = null;
    const body = response.ok ? await response.json() : null;
    return Response.json({status: response.status, body}, {headers: {"Cache-Control": "no-store"}});
  } catch (error) {
    return Response.json({status: 502, body: null, error: `${phase}: ${error.name}`});
  }
}
