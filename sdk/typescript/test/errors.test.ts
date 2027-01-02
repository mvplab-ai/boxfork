import { expect, test } from "bun:test";

import { APIError, GPUCheckFailed, NotFound } from "../src/index.ts";
import { fromResponse } from "../src/errors.ts";

test("maps a failed GPU check to its own error", () => {
  const error = fromResponse(502, "gpu_check_failed", "GPU check failed: it sees no GPU");
  expect(error).toBeInstanceOf(GPUCheckFailed);
  expect([error.status, error.code]).toEqual([502, "gpu_check_failed"]);
});

test("a sandbox that is gone is NotFound, also in an error event after status 200", () => {
  // A streamed command reports an error after its status line: a sandbox
  // killed while the daemon wakes it gives its code with status 200.
  const gone = fromResponse(200, "sandbox_not_found", "no sandbox with that id");
  expect(gone).toBeInstanceOf(NotFound);
  expect([gone.status, gone.code]).toEqual([200, "sandbox_not_found"]);
  expect(fromResponse(404, "sandbox_not_found", "no sandbox with that id")).toBeInstanceOf(NotFound);
  // Another code after status 200 is not NotFound.
  const full = fromResponse(200, "limit_reached", "the host is full");
  expect(full).toBeInstanceOf(APIError);
  expect(full).not.toBeInstanceOf(NotFound);
});
