const maxRequestBytes = 96 * 1024;

export async function POST(request: Request) {
  if (process.env.SAMTDI_LOCAL_MODE === "1") {
    return Response.json({ error: "assistant_unavailable" }, { status: 404 });
  }

  if (Number(request.headers.get("content-length")) > maxRequestBytes) {
    return Response.json({ error: "request_too_large" }, { status: 413 });
  }

  const body = await request.arrayBuffer();
  if (body.byteLength > maxRequestBytes) {
    return Response.json({ error: "request_too_large" }, { status: 413 });
  }

  const headers = new Headers({ "content-type": "application/json" });
  const authorization = request.headers.get("authorization");
  if (authorization) headers.set("authorization", authorization);

  const origin = process.env.SAMTDI_API_ORIGIN ?? "http://127.0.0.1:8080";
  try {
    const upstream = await fetch(new URL("/v2/assistant/interpret", origin), {
      method: "POST",
      headers,
      body,
      cache: "no-store",
      redirect: "error",
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(22_000)]),
    });
    const responseHeaders = new Headers({ "cache-control": "no-store" });
    for (const name of ["content-type", "x-request-id"]) {
      const value = upstream.headers.get(name);
      if (value) responseHeaders.set(name, value);
    }

    return new Response(upstream.body, { status: upstream.status, headers: responseHeaders });
  } catch {
    return Response.json({ error: "assistant_upstream_unavailable" }, { status: 502 });
  }
}
