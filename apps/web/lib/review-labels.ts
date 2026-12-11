type ReviewLike = { state: string; draft: boolean; decision: string; validation: string };

/** A merge request's status badge, in the plain words the product uses. */
export function reviewBadge(review: ReviewLike): { label: string; color: string } {
  if (review.state === "merged") return { label: "합쳤어요", color: "grape" };
  if (review.state === "stale") return { label: "닫힘", color: "gray" };
  if (review.draft) return { label: "초안", color: "gray" };
  if (review.validation === "conflict") return { label: "겹친 수정", color: "red" };
  if (review.decision === "changes_requested") return { label: "수정 요청", color: "orange" };
  if (review.decision === "approved") return { label: "승인됨", color: "teal" };
  return { label: "검토 중", color: "blue" };
}

export const reviewerStates: Record<string, string> = {
  approved: "승인", changes_requested: "수정 요청", commented: "의견", dismissed: "승인 취소됨", pending: "기다리는 중",
};

export const roleNames: Record<string, string> = { owner: "소유자", editor: "편집자", reviewer: "검토자" };

/** Short label for one review entry in the conversation. */
export function approvalLabel(state: string, dismissed: boolean) {
  if (state === "approved") return dismissed ? "승인했어요 (새 버전이 올라와 취소됨)" : "승인했어요";
  if (state === "changes_requested") return "수정을 요청했어요";
  return "의견을 남겼어요";
}
