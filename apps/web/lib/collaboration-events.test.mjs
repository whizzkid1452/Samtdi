import assert from "node:assert/strict";
import test from "node:test";
import { collaborationActivityLabel, collaborationNotice } from "./collaboration-events.ts";

test("describes pushes with the branch and how many versions arrived", () => {
  assert.equal(collaborationActivityLabel({ action: "branch.pushed", detail: { branch: "verse", commits: 2 } }), "작업 공간을 올렸어요 · verse (버전 2개)");
  assert.equal(collaborationActivityLabel({ action: "branch.pushed", detail: { branch: "intro", created: true } }), "작업 공간을 올렸어요 · intro (새 작업 공간)");
  assert.equal(collaborationActivityLabel({ action: "branch.pushed", detail: { branch: "main", commits: 1 } }), "공용 버전에 바로 올렸어요");
});

test("names the merge request in review events", () => {
  assert.equal(collaborationActivityLabel({ action: "review.merged", detail: { title: "후렴" } }), "공용 버전에 합쳤어요 · 후렴");
  assert.equal(collaborationActivityLabel({ action: "task.created", detail: {} }), undefined);
});

test("has a headline for every review notification", () => {
  for (const action of ["review.created", "review.ready", "review.approved", "review.changes_requested", "review.commented", "review.merged"]) {
    assert.ok(collaborationNotice(action));
  }
  assert.equal(collaborationNotice("reply.created"), undefined);
});
