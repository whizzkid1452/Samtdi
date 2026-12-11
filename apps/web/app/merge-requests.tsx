"use client";

import { Alert, Badge, Button, Checkbox, MultiSelect, SegmentedControl, Select, Tabs, TextInput, Textarea } from "@mantine/core";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useCallback, useEffect, useState, type FormEvent } from "react";
import { api, ApiError, describeError } from "../lib/api";
import type { components } from "../lib/api-types";
import { displayName } from "../lib/people";
import { approvalLabel, reviewBadge, reviewerStates, roleNames } from "../lib/review-labels";
import { reviewHref } from "../lib/routes";
import { AppModal } from "./app-modal";
import { ConfirmAction, type Confirmation } from "./confirm-action";
import { useProjectMembers } from "./members";
import { OpenInAyotbi } from "./open-in-ayotbi";
import { EmptyState, InlineError, LoadingRows } from "./request-states";
import type { Project } from "./workspace";

type Review = components["schemas"]["Review"];
type Approval = components["schemas"]["ReviewApproval"];
type Comment = components["schemas"]["ReviewComment"];

const when = new Intl.DateTimeFormat("ko-KR", { dateStyle: "medium", timeStyle: "short", timeZone: "Asia/Seoul" });
const reviewsPath = (projectId: string) => "/v1/projects/" + encodeURIComponent(projectId) + "/reviews";

function ReviewBadge({ review }: { review: Review }) {
  const badge = reviewBadge(review);
  return <Badge variant="light" color={badge.color} tt="none">{badge.label}</Badge>;
}

export function MergeRequests({ project, accountId }: { project: Project; accountId: string }) {
  const router = useRouter();
  const [reviews, setReviews] = useState<Review[]>();
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [filter, setFilter] = useState("open");
  const [creating, setCreating] = useState(false);
  const canWrite = project.role === "owner" || project.role === "editor";

  useEffect(() => {
    const request = new AbortController();
    api<Review[]>(reviewsPath(project.id), { signal: request.signal })
      .then((rows) => { if (!request.signal.aborted) setReviews(rows); })
      .catch((cause) => { if (!request.signal.aborted) setError(describeError(cause)); });
    return () => request.abort();
  }, [project.id, attempt]);

  const visible = reviews?.filter(({ state }) => state === filter) ?? [];
  const count = (state: string) => reviews?.filter((review) => review.state === state).length ?? 0;

  return <section aria-label="합치기 요청">
    <div className="row spread wrap section-header">
      <h2 className="section-title">합치기 요청</h2>
      {canWrite && !project.archived_at && <Button onClick={() => setCreating(true)}>합치기 요청 만들기</Button>}
    </div>
    <p className="muted">작업 공간에서 바꾼 내용을 팀이 확인하고 공용 버전에 합치는 곳이에요.</p>
    <SegmentedControl value={filter} onChange={setFilter} data={[
      { value: "open", label: "열림 " + count("open") }, { value: "merged", label: "합침 " + count("merged") },
      { value: "stale", label: "닫힘 " + count("stale") },
    ]} />
    {error && <InlineError message={error} retry={() => { setError(""); setAttempt((value) => value + 1); }} />}
    {!reviews && !error && <LoadingRows label="합치기 요청을 불러오는 중" />}
    {reviews && visible.length === 0 && <EmptyState message={filter === "open"
      ? "열린 합치기 요청이 없어요. 어엿비에서 작업 공간을 올린 뒤 요청을 만들어 보세요." : "해당하는 합치기 요청이 없어요."} />}
    {visible.length > 0 && <ul className="resource-list merge-request-list">
      {visible.map((review) => <li key={review.id} className="row spread wrap">
        <div>
          <Link className="resource-title" href={reviewHref(project.id, review.id)}>{review.title}</Link>
          <div className="muted">
            {review.branch} → 공용 버전 · {displayName({ name: review.author_name, email: review.author_email })} ·{" "}
            <time dateTime={review.created_at}>{when.format(new Date(review.created_at))}</time>
          </div>
        </div>
        <div className="row wrap">
          {review.required_approvals > 0 && <span className="muted">승인 {review.approvals}/{review.required_approvals}</span>}
          {review.unresolved_comments > 0 && <span className="muted">의견 {review.unresolved_comments}</span>}
          <ReviewBadge review={review} />
        </div>
      </li>)}
    </ul>}
    {creating && <CreateMergeRequest project={project} accountId={accountId} close={() => setCreating(false)}
      created={(review) => router.push(reviewHref(project.id, review.id))} />}
  </section>;
}

function CreateMergeRequest({ project, accountId, close, created }: {
  project: Project; accountId: string; close: () => void; created: (review: Review) => void;
}) {
  const { members } = useProjectMembers(project.id);
  const [branches, setBranches] = useState<string[]>();
  const [branch, setBranch] = useState<string | null>(null);
  const [reviewers, setReviewers] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    const request = new AbortController();
    api<components["schemas"]["NativeGitHistory"]>("/v1/projects/" + encodeURIComponent(project.id) + "/native-versions?branch=main",
      { signal: request.signal })
      .then((history) => { if (!request.signal.aborted) setBranches(history.branches.map(({ name }) => name).filter((name) => name !== "main")); })
      .catch((cause) => { if (!request.signal.aborted) { setBranches([]); setError(describeError(cause)); } });
    return () => request.abort();
  }, [project.id]);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setError("");
    try {
      created(await api<Review>(reviewsPath(project.id), { method: "POST", body: JSON.stringify({
        title: form.get("title"), source_branch: branch, description: form.get("description") ?? "",
        reviewers, draft: form.get("draft") === "on",
      }) }));
      close();
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setBusy(false);
    }
  }

  return <AppModal title="합치기 요청 만들기" close={close} busy={busy}>
    <form className="stack-form" onSubmit={(event) => void submit(event)}>
      <Select label="작업 공간" placeholder={branches ? "작업 공간을 고르세요" : "불러오는 중"} required data={branches ?? []}
        value={branch} onChange={setBranch} allowDeselect={false} searchable nothingFoundMessage="올라온 작업 공간이 없어요" />
      <TextInput label="제목" name="title" required maxLength={160} data-autofocus />
      <Textarea label="설명" name="description" maxLength={4000} autosize minRows={3} placeholder="무엇을 바꿨는지 적어 주세요" />
      <MultiSelect label="검토자" placeholder="검토를 부탁할 팀원" maxValues={10} value={reviewers} onChange={setReviewers} searchable
        data={members.filter(({ account_id }) => account_id !== accountId).map((member) => ({
          value: member.account_id, label: displayName(member) + " · " + (roleNames[member.role] ?? member.role),
        }))} />
      <Checkbox name="draft" label="초안으로 만들기 (아직 합칠 수 없어요)" />
      {error && <Alert color="red" role="alert">{error}</Alert>}
      <div className="row wrap confirm-actions">
        <Button variant="default" onClick={close} disabled={busy}>취소</Button>
        <Button type="submit" loading={busy} disabled={!branch}>요청 만들기</Button>
      </div>
    </form>
  </AppModal>;
}

export function MergeRequestDetail({ project, reviewId, accountId }: { project: Project; reviewId: string; accountId: string }) {
  const path = reviewsPath(project.id) + "/" + encodeURIComponent(reviewId);
  const [review, setReview] = useState<Review>();
  const [approvals, setApprovals] = useState<Approval[]>([]);
  const [comments, setComments] = useState<Comment[]>([]);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [reviewing, setReviewing] = useState(false);

  const reload = useCallback(() => setAttempt((value) => value + 1), []);

  useEffect(() => {
    const request = new AbortController();
    Promise.all([
      api<Review>(path, { signal: request.signal }),
      api<Approval[]>(path + "/approvals", { signal: request.signal }),
      api<Comment[]>(path + "/comments", { signal: request.signal }),
    ]).then(([nextReview, nextApprovals, nextComments]) => {
      if (request.signal.aborted) return;
      setReview(nextReview);
      setApprovals(nextApprovals);
      setComments(nextComments);
      setError("");
    }).catch((cause) => { if (!request.signal.aborted) setError(describeError(cause)); });
    return () => request.abort();
  }, [path, attempt]);

  if (error && !review) return <InlineError message={error} retry={reload} />;
  if (!review) return <LoadingRows label="합치기 요청을 불러오는 중" />;

  const canWrite = project.role === "owner" || project.role === "editor";
  const isAuthor = review.author_id === accountId;

  return <article className="merge-request" aria-labelledby="merge-request-title">
    <Link href={reviewHref(project.id)} className="muted">← 합치기 요청 목록</Link>
    <div className="row spread wrap section-header">
      <div>
        <h2 id="merge-request-title" className="section-title">{review.title}</h2>
        <div className="row wrap">
          <ReviewBadge review={review} />
          <span className="muted">{displayName({ name: review.author_name, email: review.author_email })}님이{" "}
            <code>{review.branch}</code> 작업 공간을 공용 버전에 {review.state === "merged" ? "합쳤어요" : "합치려고 해요"}</span>
        </div>
      </div>
      <div className="row wrap">
        {review.state !== "merged" && <OpenInAyotbi projectId={project.id} branch={review.branch} review={review.id} />}
        {review.state === "open" && <Button onClick={() => setReviewing(true)}>검토하기</Button>}
      </div>
    </div>
    {error && <InlineError message={error} retry={reload} />}
    <div className="merge-request-layout">
      <div>
        {review.description && <section className="panel"><p className="pre-line">{review.description}</p></section>}
        <Tabs defaultValue="conversation" keepMounted={false}>
          <Tabs.List>
            <Tabs.Tab value="conversation">대화</Tabs.Tab>
            <Tabs.Tab value="changes">바뀐 점</Tabs.Tab>
          </Tabs.List>
          <Tabs.Panel value="conversation" pt="md">
            <Conversation path={path} review={review} approvals={approvals} comments={comments}
              accountId={accountId} canWrite={canWrite} changed={reload} />
          </Tabs.Panel>
          <Tabs.Panel value="changes" pt="md">
            <Changes path={path} projectId={project.id} reviewId={review.id} />
          </Tabs.Panel>
        </Tabs>
        <MergeBox project={project} path={path} review={review} canWrite={canWrite} changed={reload} replace={setReview} />
      </div>
      <aside className="panel merge-request-reviewers" aria-label="검토자">
        <h3>검토자</h3>
        {review.reviewers.length === 0 && <p className="muted">아직 검토자가 없어요.</p>}
        <ul className="clean-list">
          {review.reviewers.map((person) => <li key={person.account_id} className="row spread wrap">
            <span>{displayName(person)} <span className="muted">· {roleNames[person.role] ?? "멤버 아님"}</span></span>
            <Badge variant="light" tt="none" color={person.state === "approved" ? "teal" : person.state === "changes_requested" ? "orange" : "gray"}>
              {reviewerStates[person.state] ?? person.state}
            </Badge>
          </li>)}
        </ul>
        {review.reviewers.some(({ counted }) => !counted) && <p className="muted">검토자 역할의 승인은 합치기 조건에 세지 않아요.</p>}
        <p className="muted">승인 {review.approvals}{review.required_approvals > 0 ? "/" + review.required_approvals : ""}명</p>
      </aside>
    </div>
    {reviewing && <ReviewDialog path={path} isAuthor={isAuthor} readOnly={!canWrite} close={() => setReviewing(false)}
      submitted={() => { setReviewing(false); reload(); }} />}
  </article>;
}

type ConversationItem = { kind: "approval"; at: string; approval: Approval } | { kind: "comment"; at: string; comment: Comment };

function Conversation({ path, review, approvals, comments, accountId, canWrite, changed }: {
  path: string; review: Review; approvals: Approval[]; comments: Comment[]; accountId: string; canWrite: boolean; changed: () => void;
}) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const items: ConversationItem[] = [
    ...approvals.map((approval) => ({ kind: "approval" as const, at: approval.created_at, approval })),
    ...comments.map((comment) => ({ kind: "comment" as const, at: comment.created_at, comment })),
  ].sort((left, right) => left.at.localeCompare(right.at));

  async function resolve(comment: Comment) {
    setBusy(comment.id);
    setError("");
    try {
      await api(path + "/comments/" + encodeURIComponent(comment.id) + "/resolve", {
        method: "POST", body: JSON.stringify({ resolved: !comment.resolved }),
      });
      changed();
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setBusy("");
    }
  }

  return <section aria-label="대화">
    {error && <InlineError message={error} />}
    {items.length === 0 && <EmptyState message="아직 남긴 의견이 없어요." />}
    <ol className="clean-list merge-request-timeline">
      {items.map((item) => item.kind === "approval" ? <li key={"a" + item.approval.id} className="panel">
        <div className="row spread wrap">
          <strong>{displayName(item.approval)} · {approvalLabel(item.approval.state, item.approval.dismissed)}</strong>
          <time className="muted" dateTime={item.at}>{when.format(new Date(item.at))}</time>
        </div>
        {item.approval.body && <p className="pre-line">{item.approval.body}</p>}
      </li> : <li key={"c" + item.comment.id} className="panel" data-resolved={item.comment.resolved || undefined}>
        <div className="row spread wrap">
          <strong>{item.comment.commit_oid === review.head_oid ? "변경 버전" : item.comment.commit_oid === review.base_oid ? "기준 버전" : "이전 버전"}
            {item.comment.position_ms != null && " · " + formatMs(item.comment.position_ms)}에 남긴 의견</strong>
          <div className="row wrap">
            {item.comment.resolved && <Badge variant="light" color="teal" tt="none">해결됨</Badge>}
            {(canWrite || item.comment.author_id === accountId) && <Button size="compact-sm" variant="default" loading={busy === item.comment.id}
              onClick={() => void resolve(item.comment)}>{item.comment.resolved ? "다시 열기" : "해결"}</Button>}
          </div>
        </div>
        <p className="pre-line">{item.comment.body}</p>
        <time className="muted" dateTime={item.at}>{when.format(new Date(item.at))}</time>
      </li>)}
    </ol>
  </section>;
}

function formatMs(value: number) {
  const seconds = Math.floor(value / 1000);
  return Math.floor(seconds / 60) + ":" + String(seconds % 60).padStart(2, "0");
}

type DiffChange = { object: { kind: string; id: string }; property?: string; before?: { present: boolean; value?: unknown; unit?: string }; after?: { present: boolean; value?: unknown; unit?: string } };
const diffObjects: Record<string, string> = { audioClip: "오디오 클립", midiClip: "MIDI 클립", track: "트랙", project: "곡",
  plugin: "플러그인", note: "노트", tempoPoint: "템포", timeSignature: "박자", pattern: "패턴" };
const diffProperties: Record<string, string> = { gainDb: "게인", pan: "좌우 위치", fadeIn: "페이드 인", fadeOut: "페이드 아웃",
  name: "이름", muted: "음소거", position: "위치", sourceLength: "길이", masterGainDb: "마스터 게인" };

function diffValue(value: DiffChange["before"]) {
  if (!value?.present) return "없음";
  const json = JSON.stringify(value.value) ?? "";
  return (json.length > 120 ? json.slice(0, 120) + "…" : json) + (value.unit ? " " + value.unit : "");
}

function Changes({ path, projectId, reviewId }: { path: string; projectId: string; reviewId: string }) {
  const [changes, setChanges] = useState<DiffChange[]>();
  const [error, setError] = useState("");

  useEffect(() => {
    const request = new AbortController();
    api<{ diff: { result?: { changes?: DiffChange[] } } }>(path + "/diff", { signal: request.signal })
      .then(({ diff }) => { if (!request.signal.aborted) setChanges(diff.result?.changes ?? []); })
      .catch((cause) => { if (!request.signal.aborted) setError(describeError(cause)); });
    return () => request.abort();
  }, [path]);

  return <section aria-label="바뀐 점">
    <div className="row spread wrap">
      <p className="muted">기준 버전(A)과 이 요청의 변경 버전(B)을 비교해요.</p>
      <Button component="a" variant="default" size="sm" href={"/review/" + encodeURIComponent(projectId) + "/" + encodeURIComponent(reviewId)}>
        소리로 A/B 비교하기
      </Button>
    </div>
    {error && <InlineError message={error} />}
    {!changes && !error && <LoadingRows label="바뀐 점을 불러오는 중" />}
    {changes?.length === 0 && <EmptyState message="음악에서 바뀐 점이 없어요." />}
    {changes && changes.length > 0 && <div className="table-scroll"><table className="merge-request-diff">
      <thead><tr><th scope="col">무엇</th><th scope="col">항목</th><th scope="col">기준 A</th><th scope="col">변경 B</th></tr></thead>
      <tbody>
        {changes.slice(0, 150).map((change, index) => {
          const property = (change.property ?? "").replace(/^\//, "");
          return <tr key={index}>
            <td title={change.object.id}>{diffObjects[change.object.kind] ?? change.object.kind}</td>
            <td>{diffProperties[property] ?? (property || "전체")}</td>
            <td>{diffValue(change.before)}</td>
            <td>{diffValue(change.after)}</td>
          </tr>;
        })}
      </tbody>
    </table></div>}
    {changes && changes.length > 150 && <p className="muted">{changes.length}개 중 150개만 보여요.</p>}
  </section>;
}

function ReviewDialog({ path, isAuthor, readOnly, close, submitted }: {
  path: string; isAuthor: boolean; readOnly: boolean; close: () => void; submitted: () => void;
}) {
  const [state, setState] = useState("commented");
  const [body, setBody] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const options = [{ value: "commented", label: "의견 남기기" }];
  if (!isAuthor) options.push({ value: "approved", label: "승인" }, { value: "changes_requested", label: "수정 요청" });

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      await api(path + "/approvals", { method: "POST", body: JSON.stringify({ state, body }) });
      submitted();
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setBusy(false);
    }
  }

  return <AppModal title="검토하기" close={close} busy={busy}>
    <form className="stack-form" onSubmit={(event) => void submit(event)}>
      <SegmentedControl fullWidth value={state} onChange={setState} data={options} />
      {isAuthor && <p className="muted">내가 만든 요청은 승인할 수 없어요. 의견만 남길 수 있어요.</p>}
      {readOnly && !isAuthor && <p className="muted">검토자 역할의 승인은 기록되지만 합치기 조건에는 세지 않아요.</p>}
      <Textarea label={state === "approved" ? "남길 말 (선택)" : "남길 말"} required={state !== "approved"} autosize minRows={3}
        maxLength={4000} value={body} onChange={(event) => setBody(event.currentTarget.value)} data-autofocus
        placeholder={state === "changes_requested" ? "무엇을 고치면 좋을지 적어 주세요" : "들어 본 느낌을 남겨 주세요"} />
      {error && <Alert color="red" role="alert">{error}</Alert>}
      <div className="row wrap confirm-actions">
        <Button variant="default" onClick={close} disabled={busy}>취소</Button>
        <Button type="submit" loading={busy}>{options.find(({ value }) => value === state)?.label}</Button>
      </div>
    </form>
  </AppModal>;
}

function MergeBox({ project, path, review, canWrite, changed, replace }: {
  project: Project; path: string; review: Review; canWrite: boolean; changed: () => void; replace: (review: Review) => void;
}) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [confirmation, setConfirmation] = useState<Confirmation>();
  const status = review.merge_status;
  const blockers = status?.blockers ?? [];
  const hasConflict = conflict || blockers.some(({ code }) => code === "conflict");

  async function run(action: string, work: () => Promise<void>) {
    setBusy(action);
    setError("");
    try {
      await work();
    } catch (cause) {
      if (cause instanceof ApiError && (cause.code === "conflict" || cause.code === "review_conflict")) setConflict(true);
      else setError(describeError(cause));
      changed();
    } finally {
      setBusy("");
    }
  }

  const ready = () => run("ready", async () => { await api(path + "/ready", { method: "POST" }); changed(); });
  const updateBranch = () => run("update", async () => {
    replace(await api<Review>(path + "/update-branch", { method: "POST" }));
    changed();
  });
  function merge(bypass: boolean, trigger: HTMLElement) {
    setConfirmation({
      title: bypass ? "기다리지 않고 합치기" : "공용 버전에 합치기",
      description: bypass ? "아직 채우지 않은 조건이 있어요. 소유자 권한으로 지금 합칠까요?" : "이 요청의 변경을 공용 버전에 합칠까요?",
      label: "합치기",
      trigger,
      run: async () => {
        try {
          replace(await api<Review>(path + "/merge" + (bypass ? "?bypass=true" : ""), { method: "POST" }));
          changed();
        } catch (cause) {
          if (cause instanceof ApiError && cause.code === "review_conflict") {
            setConflict(true);
            changed();
            return;
          }
          throw cause;
        }
      },
    });
  }

  if (review.state === "merged") return <section className="panel merge-box" data-state="merged" aria-label="합치기">
    <h3>공용 버전에 합쳤어요</h3>
    <p className="muted">합친 버전 <code>{review.merged_oid?.slice(0, 12)}</code>. 어엿비에서 공용 버전을 받으면 이 변경이 들어와요.</p>
  </section>;
  if (review.state !== "open") return <section className="panel merge-box" data-state="closed" aria-label="합치기">
    <h3>닫힌 요청이에요</h3>
    <p className="muted">작업 공간이 바뀌었거나 지워졌어요. 필요하면 새 합치기 요청을 만들어 주세요.</p>
  </section>;

  return <section className="panel merge-box" aria-label="합치기" data-state={status?.can_merge ? "ready" : "blocked"}>
    {review.draft && <div className="row spread wrap">
      <span>아직 초안이에요. 준비가 끝나면 알려 주세요.</span>
      {canWrite && <Button size="sm" variant="default" loading={busy === "ready"} onClick={() => void ready()}>준비 완료</Button>}
    </div>}
    {review.behind && !hasConflict && <div className="row spread wrap">
      <span>공용 버전에 새 변경이 있어요. 이 작업 공간에 먼저 반영할 수 있어요.</span>
      {canWrite && <Button size="sm" variant="default" loading={busy === "update"} onClick={() => void updateBranch()}>공용 버전 반영</Button>}
    </div>}
    {hasConflict && <Alert color="red" title="겹친 수정이 있어요">
      <p>공용 버전과 이 작업 공간이 같은 곳을 다르게 바꿨어요. 어엿비에서 어느 쪽을 남길지 골라 해결한 뒤 다시 올려 주세요.</p>
      <OpenInAyotbi projectId={project.id} branch={review.branch} review={review.id} label="어엿비에서 해결" />
    </Alert>}
    <h3>{status?.can_merge ? "합칠 준비가 됐어요" : "아직 합칠 수 없어요"}</h3>
    {blockers.length > 0 && <ul className="merge-conditions">
      {blockers.filter(({ code }) => code !== "conflict" || !hasConflict).map((blocker) =>
        <li key={blocker.code}>{blocker.message}</li>)}
    </ul>}
    {error && <InlineError message={error} />}
    {status?.can_merge && <Button loading={busy === "merge"} onClick={(event) => merge(false, event.currentTarget)}>합치기</Button>}
    {!status?.can_merge && status?.can_bypass && <>
      <Alert color="yellow">소유자는 조건을 기다리지 않고 합칠 수 있어요. 팀원의 확인 없이 공용 버전이 바뀌니 주의해 주세요.</Alert>
      <Button color="red.8" variant="outline" onClick={(event) => merge(true, event.currentTarget)}>기다리지 않고 합치기</Button>
    </>}
    {confirmation && <ConfirmAction confirmation={confirmation} close={() => setConfirmation(undefined)} />}
  </section>;
}
