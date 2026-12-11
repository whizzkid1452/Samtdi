import assert from "node:assert/strict";
import test from "node:test";
import { ayotbiLink } from "./ayotbi-link.ts";
import { reviewBadge } from "./review-labels.ts";

test("builds the desktop deep link with encoded values", () => {
  assert.equal(
    ayotbiLink({ origin: "https://samtdi.example/app", project: "8f0c2a4e-1d2b-4c3d-8e9f-0a1b2c3d4e5f", branch: "verse/새 후렴" }),
    "ayotbi://open?origin=https%3A%2F%2Fsamtdi.example%2Fapp&project=8f0c2a4e-1d2b-4c3d-8e9f-0a1b2c3d4e5f&branch=verse%2F%EC%83%88%20%ED%9B%84%EB%A0%B4",
  );
});

test("adds the review only when given", () => {
  const link = ayotbiLink({ origin: "https://a.test", project: "p", branch: "main", review: "r1" });
  assert.equal(link, "ayotbi://open?origin=https%3A%2F%2Fa.test&project=p&branch=main&review=r1");
});

test("shows the most important merge request status first", () => {
  const open = { state: "open", draft: false, decision: "pending", validation: "unchecked" };
  assert.equal(reviewBadge(open).label, "검토 중");
  assert.equal(reviewBadge({ ...open, decision: "approved" }).label, "승인됨");
  assert.equal(reviewBadge({ ...open, decision: "changes_requested" }).label, "수정 요청");
  assert.equal(reviewBadge({ ...open, validation: "conflict", decision: "approved" }).label, "겹친 수정");
  assert.equal(reviewBadge({ ...open, draft: true }).label, "초안");
  assert.equal(reviewBadge({ ...open, state: "merged", draft: true }).label, "합쳤어요");
});
