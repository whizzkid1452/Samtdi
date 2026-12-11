type EventLike = { action: string; detail: Record<string, unknown> };

const labels: Record<string, string> = {
  "branch.pushed": "작업 공간을 올렸어요",
  "review.created": "합치기 요청을 만들었어요",
  "review.ready": "초안을 준비 완료로 바꿨어요",
  "review.approved": "승인했어요",
  "review.changes_requested": "수정을 요청했어요",
  "review.commented": "의견을 남겼어요",
  "review.updated": "공용 버전을 반영했어요",
  "review.merged": "공용 버전에 합쳤어요",
  "protection.changed": "보호 규칙을 바꿨어요",
};

/** Activity label for collaboration events, with the branch or merge request it is about. */
export function collaborationActivityLabel(event: EventLike) {
  const label = labels[event.action];
  if (!label) return undefined;
  const { branch, title, commits } = event.detail;
  if (event.action === "branch.pushed" && branch === "main") {
    return "공용 버전에 바로 올렸어요" + (event.detail.created ? " (첫 버전)" : "");
  }
  if (event.action === "branch.pushed") {
    const count = typeof commits === "number" && commits > 0 ? " (버전 " + commits + "개)" : event.detail.created ? " (새 작업 공간)" : "";
    return label + (typeof branch === "string" ? " · " + branch : "") + count;
  }
  if (event.action === "protection.changed") return label + (event.detail.require_review ? " · 합치기 요청 필수" : " · 합치기 요청 선택");
  return label + (typeof title === "string" ? " · " + title : "");
}

const notices: Record<string, string> = {
  "review.created": "검토를 부탁받았어요",
  "review.ready": "검토할 요청이 준비됐어요",
  "review.approved": "내 요청이 승인됐어요",
  "review.changes_requested": "내 요청에 수정 요청이 왔어요",
  "review.commented": "내 요청에 의견이 달렸어요",
  "review.merged": "내 요청이 공용 버전에 합쳐졌어요",
};

/** Notification headline; undefined for actions this module does not own. */
export function collaborationNotice(action: string) {
  return notices[action];
}
