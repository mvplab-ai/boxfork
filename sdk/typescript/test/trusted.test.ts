// The tool kit offers the trusted level only with allowTrusted. The test
// server permits trusted sandboxes, so each refusal here is the kit's.
import { afterAll, afterEach, beforeAll, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { Sandbox, Snapshot, Toolkit, type ToolFormat } from "../src/index.ts";
import { startServer, type TestServer } from "./server.ts";

let server: TestServer;
let at: { url: string; apiKey: string };
const kits: Toolkit[] = [];
const kit = (options: ConstructorParameters<typeof Toolkit>[0] = {}) => {
  const k = new Toolkit({ ...at, ...options });
  kits.push(k);
  return k;
};

const NO_TRUSTED = "This session does not offer trusted sandboxes: a trusted sandbox runs without gVisor. " +
  "The person who starts the session turns them on with allowTrusted: true. Leave isolation out: the sandbox then has the host's own isolation.";
const noUse = (id: string) => `Sandbox ${id} is a trusted sandbox, which runs without gVisor, and this session does not run code in it or copy it. ` +
  "The person who starts the session permits that with allowTrusted: true.";

beforeAll(async () => {
  server = await startServer(undefined, ["--allow-trusted"]);
  at = { url: server.url, apiKey: server.key };
});

afterEach(async () => {
  for (const k of kits.splice(0)) await k.close();
  for (const info of await Sandbox.list(at)) await (await Sandbox.connect(info.id, at)).kill();
  for (const snap of await Snapshot.list(at)) await snap.delete();
});

afterAll(() => server.stop());

/** The properties of each tool's input schema, by tool name, as a format hands them over. */
async function properties(k: Toolkit, format: ToolFormat): Promise<Map<string, Record<string, unknown>>> {
  const props = new Map<string, Record<string, unknown>>();
  for (const t of await k.tools(format)) {
    const fn = (t.function ?? t) as { name: string; parameters?: { properties: Record<string, unknown> }; input_schema?: { properties: Record<string, unknown> } };
    props.set(fn.name, (fn.parameters ?? fn.input_schema)!.properties);
  }
  return props;
}

test("sandbox_create offers isolation only with allowTrusted", async () => {
  const plain = kit();
  const allowed = kit({ allowTrusted: true });
  for (const format of ["openai", "openai-responses", "anthropic", "gemini", "raw"] as const) {
    const without = await properties(plain, format);
    const withIt = await properties(allowed, format);
    expect([format, "isolation" in without.get("sandbox_create")!]).toEqual([format, false]);
    expect([format, "isolation" in withIt.get("sandbox_create")!]).toEqual([format, true]);
    // Only that property is taken away.
    const { isolation: _, ...rest } = withIt.get("sandbox_create")!;
    expect(without.get("sandbox_create")).toEqual(rest);
    for (const [name, props] of withIt) if (name !== "sandbox_create") expect([name, without.get(name)]).toEqual([name, props]);
  }
  // The schema the kit hands over again is still without it.
  expect("isolation" in (await properties(plain, "raw")).get("sandbox_create")!).toBe(false);
});

test("a request for a trusted sandbox is refused and makes none", async () => {
  const plain = kit();
  for (const isolation of ["trusted", "container", "", 1, null]) {
    const r = await plain.runTool("sandbox_create", { isolation }, "call-1");
    expect([isolation, r.isError, r.code, r.text, r.callId]).toEqual([isolation, true, "not_permitted", NO_TRUSTED, "call-1"]);
  }
  expect((await plain.runTool("sandbox_create", '{"isolation": "trusted"}')).code).toBe("not_permitted");
  expect(await Sandbox.list(at)).toEqual([]);
  expect(plain.sandboxes).toEqual([]);

  // gVisor is let through: this daemon has none, and says so itself.
  const gvisor = await plain.runTool("sandbox_create", { isolation: "gvisor" });
  expect([gvisor.isError, gvisor.code === "not_permitted"]).toEqual([true, false]);
  expect(gvisor.text).toContain("does not run sandboxes under gVisor");

  // With allowTrusted, the kit makes it.
  const allowed = kit({ allowTrusted: true });
  const made = await allowed.runTool("sandbox_create", { isolation: "trusted" });
  expect(made.isError).toBe(false);
  const id = (made.data as { id: string }).id;
  expect((await (await Sandbox.connect(id, at)).info()).isolation).toBe("trusted");
});

test("a trusted sandbox made outside the kit is not run or copied without allowTrusted", async () => {
  const trusted = await Sandbox.create({ ...at, isolation: "trusted" });
  const f = join(server.dir, "trusted.txt");
  await trusted.files.write(f, "the person's work");
  const snap = await trusted.snapshot();
  const ran = join(server.dir, "ran.txt");

  const plain = kit({ allSandboxes: true });
  const calls: [string, Record<string, unknown>][] = [
    ["sandbox_exec", { sandbox_id: trusted.id, command: `echo ran > ${ran}` }],
    ["sandbox_write_file", { sandbox_id: trusted.id, path: f, content: "the model's" }],
    ["sandbox_fork", { sandbox_id: trusted.id }],
    ["sandbox_reset", { sandbox_id: trusted.id, snapshot_id: snap.id }],
  ];
  for (const [name, args] of calls) {
    const r = await plain.runTool(name, args);
    expect([name, r.isError, r.code, r.text]).toEqual([name, true, "not_permitted", noUse(trusted.id)]);
  }
  // Nothing ran, nothing was copied, and the kit started nothing for it.
  expect(existsSync(ran)).toBe(false);
  expect((await Sandbox.list(at)).map((s) => s.id)).toEqual([trusted.id]);
  expect(plain.sandboxes).toEqual([]);
  // A tool that does not run code in it or copy it works as before.
  const read = await plain.runTool("sandbox_read_file", { sandbox_id: trusted.id, path: f });
  expect([read.isError, read.text]).toEqual([false, "the person's work"]);
  expect((await plain.runTool("sandbox_snapshot", { sandbox_id: trusted.id })).isError).toBe(false);
  expect((await plain.runTool("sandbox_list")).text).toContain(trusted.id);

  // A kit that keeps to its own gives the answer for a sandbox that is not its own first.
  const own = kit();
  const r = await own.runTool("sandbox_exec", { sandbox_id: trusted.id, command: "echo ran" });
  expect(r.code).toBe("sandbox_not_found");

  // With allowTrusted, the same calls work.
  const allowed = kit({ allSandboxes: true, allowTrusted: true });
  const exec = await allowed.runTool("sandbox_exec", { sandbox_id: trusted.id, command: `echo ran > ${ran}` });
  expect(exec.isError).toBe(false);
  expect(readFileSync(ran, "utf8")).toBe("ran\n");
  const forked = await allowed.runTool("sandbox_fork", { sandbox_id: trusted.id });
  expect(forked.isError).toBe(false);
  const copies = (await Sandbox.list(at)).filter((s) => s.id !== trusted.id);
  expect(copies.map((s) => s.isolation)).toEqual(["trusted"]);
});
