import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { localEnvironment } from "./with-local-env.mjs";

function serviceBase(env, name, fallback) {
  let url;
  try {
    url = new URL(env[name] || fallback);
  } catch {
    throw new Error(`${name} must be an HTTP(S) base URL.`);
  }
  if (
    !["http:", "https:"].includes(url.protocol) ||
    url.username ||
    url.password ||
    url.href.includes("?") ||
    url.href.includes("#") ||
    url.port === "0"
  ) {
    throw new Error(
      `${name} must be an HTTP(S) base URL without credentials, a query or fragment, or port 0.`,
    );
  }
  return url.href.replace(/\/+$/, "");
}

export function developmentCheckUrls(env) {
  const webPort = Number(env.PORT ?? 3000);
  if (!Number.isInteger(webPort) || webPort < 1 || webPort > 65535) {
    throw new Error("PORT must be an integer between 1 and 65535.");
  }
  const teamhub = serviceBase(env, "TEAMHUB_BASE_URL", "http://localhost:8080");
  const nodeServices = serviceBase(
    env,
    "TEAMHUB_NODE_SERVICES_URL",
    "http://localhost:4319",
  );
  const documentRuntime = serviceBase(
    env,
    "TEAMHUB_DOCUMENT_RUNTIME_URL",
    "http://localhost:4321",
  );
  return [
    `http://localhost:${webPort}/healthz`,
    `${teamhub}/healthz`,
    `${nodeServices}/healthz`,
    `${nodeServices}/readyz`,
    `${documentRuntime}/healthz`,
    `${documentRuntime}/readyz`,
  ];
}

export async function checkDevelopmentServices(
  env,
  { fetcher = fetch, write = (body) => process.stdout.write(body) } = {},
) {
  for (const url of developmentCheckUrls(env)) {
    let response;
    let body;
    try {
      response = await fetcher(url, {
        redirect: "manual",
        signal: AbortSignal.timeout(5_000),
      });
      body = await response.text();
    } catch (error) {
      throw new Error(`Cannot read ${url}: ${error.message}`, { cause: error });
    }
    if (!response.ok)
      throw new Error(`${url} returned HTTP ${response.status}.`);
    write(body);
  }
}

if (resolve(process.argv[1] ?? "") === fileURLToPath(import.meta.url)) {
  const root = fileURLToPath(new URL("../", import.meta.url));
  Promise.resolve()
    .then(() =>
      checkDevelopmentServices(
        localEnvironment(root, !process.env.LOCAL_ENV_FILE),
      ),
    )
    .catch((error) => {
      console.error(error.message);
      process.exitCode = 1;
    });
}
