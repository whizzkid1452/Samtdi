"use client";

import { Alert, Badge, Button, NativeSelect, Switch } from "@mantine/core";
import { useEffect, useState } from "react";
import { api, describeError } from "../lib/api";
import type { components } from "../lib/api-types";
import { AppModal } from "./app-modal";
import { InlineError, LoadingRows } from "./request-states";
import type { Project } from "./workspace";

type Protection = components["schemas"]["Protection"];
type Rules = components["schemas"]["ProtectionInput"];

const protectionPath = (projectId: string) => "/v1/projects/" + encodeURIComponent(projectId) + "/protection";

function rulesOf(protection: Protection): Rules {
  const { require_review, required_approvals, dismiss_stale, require_resolved, require_up_to_date, enforce_admins } = protection;
  return { require_review, required_approvals, dismiss_stale, require_resolved, require_up_to_date, enforce_admins };
}

const switches: { key: Exclude<keyof Rules, "required_approvals">; label: string; description: string }[] = [
  { key: "require_review", label: "합치기 요청 필수", description: "공용 버전은 합치기 요청을 거쳐서만 바꿀 수 있어요. 어엿비에서 공용 버전에 바로 올리면 막혀요." },
  { key: "dismiss_stale", label: "새 버전 시 승인 취소", description: "작업 공간에 새 버전이 올라오면 이전 승인을 취소해요. 바뀐 내용을 다시 확인받을 수 있어요." },
  { key: "require_resolved", label: "의견 해결 필수", description: "남은 의견을 모두 해결해야 합칠 수 있어요." },
  { key: "require_up_to_date", label: "최신 공용 버전 반영 필수", description: "공용 버전의 새 변경을 작업 공간에 먼저 반영해야 합칠 수 있어요." },
  { key: "enforce_admins", label: "소유자도 적용", description: "소유자도 위 규칙을 지켜야 해요. 끄면 소유자는 조건을 기다리지 않고 합칠 수 있어요." },
];

/** 보호 규칙: GitHub-style branch protection for the shared version. Everyone can read it; only owners change it. */
export function ProjectProtection({ project, revision }: { project: Project; revision: number }) {
  const [saved, setSaved] = useState<Rules>();
  const [draft, setDraft] = useState<Rules>();
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const canEdit = project.role === "owner" && !project.archived_at;

  useEffect(() => {
    const request = new AbortController();
    api<Protection>(protectionPath(project.id), { signal: request.signal }).then((protection) => {
      if (request.signal.aborted) return;
      setSaved(rulesOf(protection));
      setDraft(rulesOf(protection));
    }).catch((cause) => { if (!request.signal.aborted) setError(describeError(cause)); });
    return () => request.abort();
  }, [project.id, revision, attempt]);

  async function save() {
    if (!draft) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const next = rulesOf(await api<Protection>(protectionPath(project.id), { method: "PUT", body: JSON.stringify(draft) }));
      setSaved(next);
      setDraft(next);
      setNotice("보호 규칙을 저장했어요.");
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setBusy(false);
    }
  }

  const changed = JSON.stringify(saved) !== JSON.stringify(draft);

  return <section className="panel" aria-labelledby="protection-title">
    <h2 id="protection-title">보호 규칙</h2>
    <p className="muted">공용 버전을 누가 어떻게 바꿀 수 있는지 정해요.{!canEdit && " 소유자만 바꿀 수 있어요."}</p>
    {error && <InlineError message={error} retry={saved ? undefined : () => { setError(""); setAttempt((value) => value + 1); }} />}
    {!draft && !error && <LoadingRows label="보호 규칙을 불러오는 중" />}
    {draft && <div className="protection-rules">
      {switches.map(({ key, label, description }) => <div key={key} className="protection-rule">
        <Switch label={label} description={description} checked={draft[key]} disabled={!canEdit || busy}
          onChange={(event) => setDraft({ ...draft, [key]: event.currentTarget.checked })} />
        {key === "require_review" && <NativeSelect className="protection-approvals" label="필요한 승인 수"
          description="편집자·소유자의 승인만 세요. 요청을 만든 사람의 승인은 세지 않아요."
          disabled={!canEdit || busy || !draft.require_review} value={String(draft.required_approvals)}
          data={[0, 1, 2, 3, 4, 5].map((count) => ({ value: String(count), label: count + "명" }))}
          onChange={(event) => setDraft({ ...draft, required_approvals: Number(event.currentTarget.value) })} />}
      </div>)}
      <div className="protection-rule protection-locked">
        <div className="row spread wrap"><strong>공용 버전 지우기·덮어쓰기 금지</strong><Badge variant="light" color="gray" tt="none">항상 켜짐</Badge></div>
        <p className="muted">공용 버전은 아무도 지우거나 이전 기록을 덮어쓸 수 없어요.</p>
      </div>
      <div className="protection-rule protection-locked">
        <div className="row spread wrap"><strong>곡 파일 검사</strong><Badge variant="light" color="gray" tt="none">항상 켜짐</Badge></div>
        <p className="muted">올린 버전의 곡 파일과 음원이 온전한지 항상 확인해요.</p>
      </div>
    </div>}
    {notice && <p role="status">{notice}</p>}
    {canEdit && draft && <div className="row wrap">
      <Button loading={busy} disabled={!changed} onClick={() => void save()}>저장</Button>
      {changed && <Button variant="default" disabled={busy} onClick={() => setDraft(saved)}>되돌리기</Button>}
    </div>}
  </section>;
}

/** W13: after the first teammate joins an unprotected project, suggest requiring one approval. */
export function ProtectionSuggestion({ projectId, close, enabled }: { projectId: string; close: () => void; enabled: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function enable() {
    setBusy(true);
    setError("");
    try {
      const current = await api<Protection>(protectionPath(projectId));
      await api(protectionPath(projectId), { method: "PUT", body: JSON.stringify({ ...rulesOf(current), require_review: true, required_approvals: 1 }) });
      enabled();
      close();
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setBusy(false);
    }
  }

  return <AppModal title="공용 버전을 보호할까요?" close={close} busy={busy} fullscreenOnMobile={false}>
    <p>이제 함께 작업하는 팀원이 생겼어요. <strong>합치기 요청 필수</strong>와 <strong>승인 1명</strong>을 켜면, 누군가의 변경이 공용 버전에 들어가기 전에 다른 팀원이 한 번 들어 보고 승인해요.</p>
    <p className="muted">나중에 설정의 보호 규칙에서 언제든 바꿀 수 있어요.</p>
    {error && <Alert color="red" role="alert">{error}</Alert>}
    <div className="row wrap confirm-actions">
      <Button variant="default" disabled={busy} onClick={close}>나중에</Button>
      <Button loading={busy} onClick={() => void enable()} data-autofocus>켜기</Button>
    </div>
  </AppModal>;
}

/** Whether to suggest protection after an invite: only for the first teammate of a project whose review rule is off. */
export async function shouldSuggestProtection(projectId: string, membersBeforeInvite: number) {
  const key = "samtdi:protection-suggested:" + projectId;
  if (membersBeforeInvite > 1 || window.localStorage.getItem(key)) return false;
  window.localStorage.setItem(key, "1");
  try {
    const protection = await api<Protection>(protectionPath(projectId));
    return !protection.require_review;
  } catch {
    return false;
  }
}
