import { test, expect, type Page } from "@playwright/test";
import { createHmac, randomBytes, randomUUID } from "crypto";

const HUB_URL =
  process.env.BASE_URL ?? "https://localhost/.well-known/mercure";
const JWT_ISSUER = process.env.JWT_ISSUER ?? new URL(HUB_URL).origin;
const JWT_SECRET =
  process.env.JWT_SECRET ?? "!ChangeThisMercureHubJWTSecretKey!";

function randomString() {
  return randomBytes(20).toString("hex");
}

function base64url(input: string | Buffer) {
  return Buffer.from(input).toString("base64url");
}

// RFC 9068 access token (typ at+jwt, aud the hub resource identifier, iss
// the trusted issuer) granting publish and subscribe on every topic.
function accessToken() {
  const header = base64url(JSON.stringify({ alg: "HS256", typ: "at+jwt" }));
  const payload = base64url(
    JSON.stringify({
      iss: JWT_ISSUER,
      aud: HUB_URL,
      sub: `urn:uuid:${randomUUID()}`,
      client_id: JWT_ISSUER,
      iat: Math.floor(Date.now() / 1000),
      exp: Math.floor(Date.now() / 1000) + 3600,
      jti: `urn:uuid:${randomUUID()}`,
      authorization_details: [
        {
          type: "https://mercure.rocks/authorization-detail",
          actions: ["publish", "subscribe"],
          topics: [{ match: "*" }],
        },
      ],
    }),
  );
  const signature = createHmac("sha256", JWT_SECRET)
    .update(`${header}.${payload}`)
    .digest("base64url");

  return `${header}.${payload}.${signature}`;
}

const hubPath = new URL(HUB_URL).pathname;

test.beforeEach(async ({ page }) => await page.goto("/"));

test.describe("Publish update", () => {
  const randomStrings: string[] = Array.from({ length: 6 }, randomString);

  type Data = {
    name: string;
    updateTopics: string[];
    topicSelectors: string[];
    mustBeReceived: boolean;
    updateID?: string;
    private?: true;
  };

  const dataset: Data[] = [
    {
      name: "raw string",
      mustBeReceived: true,
      updateTopics: [randomStrings[0]],
      topicSelectors: [randomStrings[0]],
    },
    {
      name: "multiple topic selectors",
      mustBeReceived: true,
      updateTopics: [randomStrings[2]],
      topicSelectors: ["foo", randomStrings[2]],
    },
    {
      name: "alternate topic",
      mustBeReceived: true,
      updateTopics: [randomStrings[1], randomStrings[5]],
      topicSelectors: [randomStrings[5]],
    },
    {
      name: "URI",
      mustBeReceived: true,
      updateTopics: [`https://example.net/foo/${randomStrings[3]}`],
      topicSelectors: [`https://example.net/foo/${randomStrings[3]}`],
    },
    {
      name: "URL pattern",
      mustBeReceived: true,
      updateTopics: [`https://example.net/foo/${randomStrings[4]}`],
      topicSelectors: ["https://example.net/foo/:random"],
    },
    {
      name: "nonmatching raw string",
      mustBeReceived: false,
      updateTopics: [`will-not-match`],
      topicSelectors: ["another-name"],
    },
    {
      name: "nonmatching URI",
      mustBeReceived: false,
      updateTopics: [`https://example.net/foo/will-not-match`],
      topicSelectors: ["https://example.net/foo/another-name"],
    },
    {
      name: "nonmatching URL pattern",
      mustBeReceived: false,
      updateTopics: [`https://example.net/foo/will-not-match`],
      topicSelectors: ["https://example.net/bar/:var"],
    },
    {
      name: "private raw string",
      mustBeReceived: false,
      private: true,
      updateTopics: [randomStrings[0]],
      topicSelectors: [randomStrings[0]],
    },
    {
      name: "private URI",
      mustBeReceived: false,
      private: true,
      updateTopics: [`https://example.net/foo/${randomStrings[3]}`],
      topicSelectors: [`https://example.net/foo/${randomStrings[3]}`],
    },
    {
      name: "private URL pattern",
      mustBeReceived: false,
      private: true,
      updateTopics: [`https://example.net/foo/${randomStrings[4]}`],
      topicSelectors: ["https://example.net/foo/:random"],
    },
  ];

  for (const data of dataset) {
    test(data.name, async ({ page }) => {
      page.on("console", (msg) => console.log(msg.text()));

      data.updateID = `id-${JSON.stringify(data.updateTopics)}`;

      const { received, contentType, status, body } = await page.evaluate(
        async ({ data, hubPath, token }) => {
          const receivedResult = Symbol("received");
          const notReceivedResult = Symbol("not received");

          let resolveReady: () => void;
          const ready = new Promise((resolve) => {
            resolveReady = () => resolve(true);
          });

          let resolveReceived: () => void;
          const received = new Promise((resolve) => {
            resolveReceived = () => resolve(receivedResult);
          });

          const timeout = new Promise((resolve) =>
            setTimeout(resolve, 2000, notReceivedResult),
          );

          const url = new window.URL(hubPath, window.origin);
          // The `match` query parameter selects exact matching;
          // `match_urlpattern` selects the URL Pattern matcher. Selectors
          // carrying a `:param` placeholder go through the latter.
          const paramName = (selector: string): string => {
            if (/\/:[A-Za-z_]/.test(selector)) return "match_urlpattern";
            return "match";
          };
          data.topicSelectors.forEach((topicSelector) =>
            url.searchParams.append(paramName(topicSelector), topicSelector),
          );

          const event = new window.URLSearchParams();
          data.updateTopics.forEach((updateTopic) =>
            event.append("topic", updateTopic),
          );
          event.set("id", data.updateID);
          event.set(
            "data",
            `data for

        ${data.name}`,
          );
          if (data.private) event.set("private", "on");

          console.log(`data: ${JSON.stringify(data)}`);

          console.log(`creating EventSource: ${url}`);
          const es = new EventSource(url);
          console.log("EventSource created");

          es.onopen = () => {
            console.log("EventSource opened");
            resolveReady();
          };

          es.onmessage = (e) => {
            console.log(`EventSource event received: ${e.data}`);
            if (
              e.type === "message" &&
              e.lastEventId === event.get("id") &&
              e.data === event.get("data")
            ) {
              es.close();
              resolveReceived();
            }
          };

          await ready; // Wait for the EventSource to be ready

          console.log(`Creating POST request: ${event.toString()}`);
          const resp = await fetch(hubPath, {
            method: "POST",
            headers: { Authorization: `Bearer ${token}` },
            body: event,
          });

          const id = await resp.text();
          console.log(
            `POST request done: ${JSON.stringify({ status: resp.status, id, event: event.toString() })}`,
          );

          switch (await Promise.race([received, timeout])) {
            case receivedResult:
              return {
                received: true,
                contentType: resp.headers.get("Content-Type"),
                status: resp.status,
                body: id,
              };

            case notReceivedResult:
              es.close();
              return {
                received: false,
              };
          }
        },
        { data, hubPath, token: accessToken() },
      );

      expect(received).toBe(data.mustBeReceived);

      if (data.mustBeReceived) {
        expect(contentType).toMatch(/^text\/plain(?:$|;.*)/);
        expect(status).toBe(200);
        if (process.env.CUSTOM_ID) expect(body).toBe(data.updateID);
      }
    });
  }
});

async function postUpdate(page: Page, body: string, token?: string) {
  return page.evaluate(
    async ({ hubPath, body, token }) => {
      const resp = await fetch(hubPath, {
        method: "POST",
        headers: {
          "Content-Type": "application/x-www-form-urlencoded",
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
        },
        body,
      });

      return {
        status: resp.status,
        wwwAuthenticate: resp.headers.get("WWW-Authenticate"),
      };
    },
    { hubPath, body, token },
  );
}

test.describe("Reject invalid publications", () => {
  const invalid: [string, string][] = [
    ["missing topic", "data=foo"],
    ["wildcard topic", "topic=*"],
    ["reserved namespace", `topic=${encodeURIComponent(`${hubPath}/subscriptions/exact/a/b`)}`],
    [
      "absolute reserved namespace",
      `topic=${encodeURIComponent(new URL(`${hubPath}/x`, HUB_URL).href)}`,
    ],
    ["percent-encoded reserved namespace", `topic=${encodeURIComponent(hubPath.replace(/e$/, "%65"))}`],
    ["control character in topic", "topic=a%0Ab"],
    ["reserved mercure type", "topic=a&type=mercure"],
    ["reserved earliest id", "topic=a&id=earliest"],
    ["fragment id", "topic=a&id=%23foo"],
    ["non-digit retry", "topic=a&retry=1s"],
  ];

  for (const [name, body] of invalid) {
    test(name, async ({ page }) => {
      const { status } = await postUpdate(page, body, accessToken());
      expect(status).toBe(400);
    });
  }

  test("missing token", async ({ page }) => {
    const { status, wwwAuthenticate } = await postUpdate(page, "topic=a");
    expect(status).toBe(401);
    expect(wwwAuthenticate).toMatch(/^Bearer/i);
    expect(wwwAuthenticate).not.toMatch(/error=/);
  });

  test("invalid token", async ({ page }) => {
    const token = accessToken();
    const { status, wwwAuthenticate } = await postUpdate(
      page,
      "topic=a",
      `${token.slice(0, -4)}AAAA`,
    );
    expect(status).toBe(401);
    expect(wwwAuthenticate).toMatch(/error="invalid_token"/);
  });
});

test.describe("Reject invalid subscriptions", () => {
  for (const query of ["", "matchfoo=a", "match_regex=a", "MATCH=a"]) {
    test(`query "${query}"`, async ({ page }) => {
      const status = await page.evaluate(
        async ({ hubPath, query }) =>
          (await fetch(`${hubPath}?${query}`)).status,
        { hubPath, query },
      );
      expect(status).toBe(400);
    });
  }
});

test("reconciliation with last_event_id", async ({ page }) => {
  test.skip(!process.env.CUSTOM_ID, "requires a hub honoring update IDs");

  const topic = `https://example.net/reconciliation/${randomString()}`;
  const [first, second] = [randomString(), randomString()];
  const token = accessToken();

  for (const id of [first, second]) {
    const params = new URLSearchParams({ topic, id, data: id });
    const { status } = await postUpdate(page, params.toString(), token);
    expect(status).toBe(200);
  }

  const { data, lastEventId } = await page.evaluate(
    async ({ hubPath, topic, first }) => {
      const url = new URL(hubPath, window.origin);
      url.searchParams.append("match", topic);
      url.searchParams.append("last_event_id", first);

      const resp = await fetch(url);
      const lastEventId = resp.headers.get("Mercure-Last-Event-ID");
      const reader = resp.body!.pipeThrough(new TextDecoderStream()).getReader();

      let buffer = "";
      while (!buffer.includes("data: ")) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += value;
      }
      await reader.cancel();

      return { data: buffer.match(/^data: (.*)$/m)?.[1], lastEventId };
    },
    { hubPath, topic, first },
  );

  expect(lastEventId).toBe(first);
  expect(data).toBe(second);
});
