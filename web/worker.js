// Cloudflare Worker edge router for get.dingjiai.com.
// Replaces the legacy HTML+PowerShell polyglot file with clean User-Agent routing:
//   - PowerShell / curl / Wget clients receive pure text/plain install.ps1 (zero HTML comment tricks, zero AMSI false positives).
//   - Web browsers receive standard UTF-8 <!DOCTYPE html> index.html.

const CLI_UA_RE = /\b(PowerShell|WindowsPowerShell|Invoke-RestMethod|Invoke-WebRequest|curl|libcurl|Wget)\b/i;

export function resolveRoute(pathname, userAgent = "", accept = "") {
  const cleanPath = String(pathname || "/").replace(/^\/+/, "").replace(/\/+$/, "");
  const isBrowserHtml = /\btext\/html\b/i.test(accept) && !/\b(PowerShell|WindowsPowerShell)\b/i.test(userAgent);
  const isCli = CLI_UA_RE.test(userAgent) && !isBrowserHtml;

  if (cleanPath === "" || cleanPath === "index.html") {
    return isCli
      ? { key: "install.ps1", contentType: "text/plain; charset=utf-8", vary: true, immutable: false }
      : { key: "index.html", contentType: "text/html; charset=utf-8", vary: true, immutable: false };
  }

  if (cleanPath === "beta" || cleanPath === "beta/index.html") {
    return isCli
      ? { key: "beta/install.ps1", contentType: "text/plain; charset=utf-8", vary: true, immutable: false }
      : { key: "beta/index.html", contentType: "text/html; charset=utf-8", vary: true, immutable: false };
  }

  if (cleanPath === "install.ps1" || cleanPath === "beta/install.ps1") {
    return { key: cleanPath, contentType: "text/plain; charset=utf-8", vary: false, immutable: false };
  }

  if (cleanPath === "manifest.json" || cleanPath === "beta/manifest.json") {
    return { key: cleanPath, contentType: "application/json; charset=utf-8", vary: false, immutable: false };
  }

  if (cleanPath.startsWith("releases/")) {
    let contentType = "application/octet-stream";
    if (cleanPath.endsWith(".zip")) {
      contentType = "application/zip";
    } else if (cleanPath.endsWith(".txt")) {
      contentType = "text/plain; charset=utf-8";
    } else if (cleanPath.endsWith(".json")) {
      contentType = "application/json; charset=utf-8";
    }
    const immutable = !cleanPath.endsWith("/manifest.json");
    return { key: cleanPath, contentType, vary: false, immutable };
  }

  return null;
}

export default {
  async fetch(request, env) {
    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response("Method Not Allowed\n", {
        status: 405,
        headers: {
          Allow: "GET, HEAD",
          "Content-Type": "text/plain; charset=utf-8",
        },
      });
    }

    const url = new URL(request.url);
    const route = resolveRoute(
      url.pathname,
      request.headers.get("User-Agent") || "",
      request.headers.get("Accept") || "",
    );

    if (!route) {
      return new Response("Not Found\n", {
        status: 404,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      });
    }

    const bucket = env && (env.R2_BUCKET || env.ARTIFACTS_BUCKET);
    if (!bucket || typeof bucket.get !== "function") {
      return new Response("Storage Binding Unavailable\n", {
        status: 503,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      });
    }

    const obj = await bucket.get(route.key);
    if (!obj) {
      return new Response("Not Found\n", {
        status: 404,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      });
    }

    const headers = new Headers();
    headers.set("Content-Type", route.contentType);
    headers.set("X-Content-Type-Options", "nosniff");
    headers.set(
      "Cache-Control",
      route.immutable ? "public, max-age=31536000, immutable" : "public, max-age=300, no-transform",
    );
    if (route.vary) {
      headers.set("Vary", "User-Agent, Accept");
    }
    if (obj.httpEtag) {
      headers.set("ETag", obj.httpEtag);
    }

    if (request.method === "HEAD") {
      return new Response(null, { status: 200, headers });
    }
    return new Response(obj.body, { status: 200, headers });
  },
};
