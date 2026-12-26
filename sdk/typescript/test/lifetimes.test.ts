// The tool kit keeps the lifetimes it sets within the host's limit, which
// GET /v1/info gives as max_timeout_seconds. The test server with
// --max-timeout 10m has a limit of 600 seconds; the other has none.
import { afterAll, afterEach, beforeAll, expect, test } from "bun:test";

import { Sandbox, Toolkit } from "../src/index.ts";
import { startServer, type TestServer, until } from "./server.ts";

let limited: TestServer;
let free: TestServer;
const kits: Toolkit[] = [];
const kit = (server: TestServer, options: ConstructorParameters<typeof Toolkit>[0] = {}) => {
  const k = new Toolkit({ url: server.url, apiKey: server.key, ...options });
  kits.push(k);
  return k;
};
const now = () => Date.now() / 1000;
const near = (a: number, b: number, delta = 10) => expect(Math.abs(a - b)).toBeLessThan(delta);
const left = async (server: TestServer, id: string) =>
  (await (await Sandbox.connect(id, { url: server.url, apiKey: server.key })).info()).expiresAt!.getTime() / 1000 - now();

const WARNING = "The host limits the sandbox lifetime to 10m0s. The sandbox may end before the command reaches its time limit.";

beforeAll(async () => {
  limited = await startServer(undefined, ["--max-timeout", "10m"]);
  free = await startServer();
});

afterEach(async () => {
  for (const k of kits.splice(0)) await k.close();
});

afterAll(() => {
  limited.stop();
  free.stop();
});

test("with default settings the kit starts its sandbox on a host with a limit under its idle time", async () => {
  const k = kit(limited);
  const r = await k.runTool("sandbox_exec", { command: "echo from-the-kit" });
  expect(r.isError).toBe(false);
  expect((r.data as { stdout: string }).stdout).toBe("from-the-kit\n");
  expect(r.text).not.toContain("The host limits");
  const [own] = k.sandboxes;
  near(await left(limited, own!), 600);

  // The kit gives sandbox_create and sandbox_fork the limit in place of its idle time.
  const made = await k.runTool("sandbox_create", {});
  expect(made.isError).toBe(false);
  const forked = await k.runTool("sandbox_fork", {});
  expect(forked.isError).toBe(false);
  expect(k.sandboxes.length).toBe(3);
  for (const id of k.sandboxes) near(await left(limited, id), 600);

  // A lifetime that the model gives itself is not changed: the daemon refuses it.
  const own900 = await k.runTool("sandbox_create", { timeout_seconds: 900 });
  expect(own900.isError).toBe(true);
  expect(own900.text).toContain("over this host's limit");
});

test("a command whose time limit is over the host's limit carries a warning", async () => {
  const k = kit(limited);
  const r = await k.runTool("sandbox_exec", { command: "echo long", timeout_seconds: 900 });
  expect(r.isError).toBe(false);
  const [note, warning, rest] = r.text.split("\n\n");
  expect(note).toContain("started for this session");
  expect(warning).toBe(WARNING);
  expect(rest).toContain("long");
  // Its sandbox still lives no longer than the host lets it.
  expect(await left(limited, k.sandboxes[0]!)).toBeLessThanOrEqual(600);

  // Not for a command within the limit, one in the background, or in a
  // sandbox whose lifetime the model chose.
  expect((await k.runTool("sandbox_exec", { command: "true", timeout_seconds: 600 })).text).not.toContain("The host limits");
  expect((await k.runTool("sandbox_exec", { command: "true", timeout_seconds: 900, background: true })).text).not.toContain("The host limits");
  const chosen = (await k.runTool("sandbox_create", { timeout_seconds: 300 })).data as { id: string };
  const there = await k.runTool("sandbox_exec", { sandbox_id: chosen.id, command: "true", timeout_seconds: 900 });
  expect([there.isError, there.text.includes("The host limits")]).toEqual([false, false]);
});

test("a sandbox is kept alive up to the host's limit while a long command runs", async () => {
  // Its idle time is 300 s. While the command runs the kit asks for its
  // idle time and the longest call, which is over the limit: it asks for
  // the limit instead.
  const k = kit(limited, { idleTimeout: 300 });
  await k.runTool("sandbox_exec", { command: "true" });
  const id = k.sandboxes[0]!;
  near(await left(limited, id), 300);
  const running = k.runTool("sandbox_exec", { command: "sleep 2", timeout_seconds: 900 });
  await until(async () => (await left(limited, id)) > 590, "the lifetime of the sandbox while the command runs", 1.5);
  expect((await running).isError).toBe(false);
  near(await left(limited, id), 300);
});

test("on a host that reports no limit the lifetimes are as before", async () => {
  const k = kit(free);
  const r = await k.runTool("sandbox_exec", { command: "true", timeout_seconds: 900 });
  expect([r.isError, r.text.includes("The host limits")]).toEqual([false, false]);
  near(await left(free, k.sandboxes[0]!), 1800);
  const made = (await k.runTool("sandbox_create", {})).data as { id: string };
  near(await left(free, made.id), 1800);
  const longer = kit(free, { idleTimeout: 2400 });
  await longer.runTool("sandbox_exec", { command: "true" });
  near(await left(free, longer.sandboxes[0]!), 2400);
});
