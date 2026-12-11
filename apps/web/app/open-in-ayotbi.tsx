"use client";

import { Button, type ButtonProps } from "@mantine/core";
import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "../lib/api";
import { ayotbiLink } from "../lib/ayotbi-link";
import { AppModal } from "./app-modal";

type Opening = { link: string; origin: string; state: "opening" | "fallback" };

/** Resolves the collaboration origin the desktop app connects to; the version list reports it. */
async function collaborationOrigin(projectId: string) {
  try {
    const history = await api<{ origin?: string }>("/v1/projects/" + encodeURIComponent(projectId) + "/native-versions?branch=main");
    if (history.origin) return history.origin;
  } catch {
    // The web origin proxies the collaboration API, so it is a safe fallback.
  }
  return window.location.origin;
}

/** "어엿비에서 열기": opens the desktop app on a branch (and merge request) and explains what to do if nothing opens. */
export function OpenInAyotbi({ projectId, branch, review, origin, label = "어엿비에서 열기", ...button }: {
  projectId: string; branch: string; review?: string; origin?: string; label?: string;
} & Omit<ButtonProps, "children">) {
  const [opening, setOpening] = useState<Opening>();
  const trigger = useRef<HTMLButtonElement>(null);
  const waiting = opening?.state === "opening";
  const focusTrigger = useCallback(() => trigger.current, []);

  useEffect(() => {
    if (!waiting) return;
    let left = false;
    const away = () => { left = true; };
    const visibility = () => { if (document.hidden) left = true; };
    window.addEventListener("blur", away);
    document.addEventListener("visibilitychange", visibility);
    const timer = window.setTimeout(() => {
      setOpening((current) => current && (left ? undefined : { ...current, state: "fallback" }));
    }, 2500);
    return () => {
      window.clearTimeout(timer);
      window.removeEventListener("blur", away);
      document.removeEventListener("visibilitychange", visibility);
    };
  }, [waiting]);

  async function open() {
    const resolved = origin || await collaborationOrigin(projectId);
    const link = ayotbiLink({ origin: resolved, project: projectId, branch, review });
    setOpening({ link, origin: resolved, state: "opening" });
    window.location.href = link;
  }

  return <>
    <Button ref={trigger} variant="light" {...button} onClick={() => void open()}>{label}</Button>
    {opening && <AppModal title={opening.state === "opening" ? "어엿비 여는 중…" : "어엿비가 열리지 않았나요?"}
      close={() => setOpening(undefined)} returnFocusTo={focusTrigger} fullscreenOnMobile={false}>
      {opening.state === "opening" ? <p role="status">어엿비에서 <strong>{branch}</strong> 작업 공간을 여는 중이에요. 브라우저가 묻는다면 열기를 눌러 주세요.</p> : <>
        <p>이 컴퓨터에 어엿비가 설치되어 있는지 확인해 주세요. 설치되어 있다면 아래 버튼으로 다시 열 수 있어요.</p>
        <p className="muted">열리지 않으면 어엿비의 협업 연결에 아래 정보를 직접 넣어 주세요.</p>
        <dl className="ayotbi-link-details">
          <dt>협업 서버</dt><dd><code>{opening.origin}</code></dd>
          <dt>프로젝트 ID</dt><dd><code>{projectId}</code></dd>
          <dt>작업 공간</dt><dd><code>{branch}</code></dd>
        </dl>
      </>}
      <div className="row wrap confirm-actions">
        <Button variant="default" onClick={() => setOpening(undefined)}>닫기</Button>
        {opening.state === "fallback" && <Button component="a" href={opening.link}
          onClick={() => setOpening({ ...opening, state: "opening" })}>다시 열기</Button>}
      </div>
    </AppModal>}
  </>;
}
