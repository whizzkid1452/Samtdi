"use client";

import { Badge, Button, Popover } from "@mantine/core";
import Link from "next/link";
import { useCallback, useEffect, useRef, useState } from "react";
import { api, describeError } from "../lib/api";
import type { components } from "../lib/api-types";
import { collaborationNotice } from "../lib/collaboration-events";
import { reviewHref, taskHref, versionLink } from "../lib/routes";
import { EmptyState, InlineError } from "./request-states";

type Inbox = components["schemas"]["Inbox"];

export function Notifications() {
  const [opened, setOpened] = useState(false);
  const [inbox, setInbox] = useState<Inbox>({ items: [], unread: 0 });
  const [error, setError] = useState("");
  const [marking, setMarking] = useState(false);
  const [loadingPage, setLoadingPage] = useState(false);
  const pendingRefresh = useRef<AbortController | null>(null);

  const refresh = useCallback(() => {
    pendingRefresh.current?.abort();
    const request = new AbortController();
    pendingRefresh.current = request;

    return api<Inbox>("/v1/notifications", { signal: request.signal }).then((result) => {
      if (request.signal.aborted) return;

      setInbox(result);
      setError("");
    }).catch((cause) => {
      if (!request.signal.aborted) setError(describeError(cause));
    });
  }, []);

  useEffect(() => {
    function onWindowFocus() {
      void refresh();
    }

    void refresh();
    window.addEventListener("focus", onWindowFocus);
    return () => {
      window.removeEventListener("focus", onWindowFocus);
      pendingRefresh.current?.abort();
    };
  }, [refresh]);

  function changeOpened(value: boolean) {
    setOpened(value);
    if (value) void refresh();
  }

  async function markRead(id?: string) {
    if (marking) return;

    setMarking(true);
    try {
      const path = id ? "/" + encodeURIComponent(id) + "/read" : "/read-all";
      await api("/v1/notifications" + path, { method: "POST" });
      await refresh();
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setMarking(false);
    }
  }

  async function loadMore() {
    const id = inbox.items.at(-1)?.id;
    if (!id || loadingPage) return;

    setLoadingPage(true);
    try {
      const next = await api<Inbox>("/v1/notifications?" + new URLSearchParams({ before: id }));
      setInbox((old) => old.items.at(-1)?.id === id ? {
        unread: next.unread,
        items: [...old.items, ...next.items.filter((item) => !old.items.some((entry) => entry.id === item.id))],
      } : old);
      setError("");
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setLoadingPage(false);
    }
  }

  return (
    <Popover opened={opened} onChange={changeOpened} onDismiss={() => setOpened(false)}
      trapFocus returnFocus position="bottom-end" width="min(22rem, calc(100vw - 2rem))" shadow="sm">
      <Popover.Target>
        <Button variant="subtle" size="sm" onClick={() => changeOpened(!opened)} rightSection={inbox.unread > 0 && <Badge size="sm">{inbox.unread}</Badge>}>
          알림
        </Button>
      </Popover.Target>
      <Popover.Dropdown className="notification-popover">
        <section aria-label="알림 목록">
          <div className="row spread wrap notification-heading">
            <strong>알림</strong>
            <Button variant="subtle" size="compact-sm" disabled={inbox.unread === 0} loading={marking}
              onClick={() => void markRead()}>모두 읽음</Button>
          </div>
          {error && <InlineError message={error} retry={() => void refresh()} />}
          {!error && inbox.items.length === 0 && <EmptyState message="받은 알림이 없습니다." />}
          <ul className="clean-list">
            {inbox.items.map((notice) => {
              const review = notice.action.startsWith("review.");
              const href = notice.version_id ? versionLink(notice.project_id, notice.version_id, notice.note_id)
                : review ? reviewHref(notice.project_id, notice.subject_id) : taskHref(notice.project_id, notice.subject_id);

              return (
                <li key={notice.id} data-unread={!notice.read_at || undefined}>
                  <div className="row spread">
                    <Link href={href} onNavigate={() => setOpened(false)}>
                      {collaborationNotice(notice.action) ?? (notice.action === "reply.created" ? "새 답글" : "작업이 배정됐습니다")}
                    </Link>
                    {!notice.read_at && <Button variant="default" size="compact-sm" disabled={marking} onClick={() => void markRead(notice.id)}>읽음</Button>}
                  </div>
                  <small className="muted">{notice.project_title}{notice.actor_name ? " · " + notice.actor_name : ""}</small>
                  {notice.title && <p>{notice.title}{review && notice.branch ? " · " + notice.branch : ""}</p>}
                </li>
              );
            })}
          </ul>
          {inbox.items.length > 0 && inbox.items.length % 50 === 0 && (
            <Button variant="default" size="compact-sm" loading={loadingPage} onClick={() => void loadMore()}>이전 알림 더 보기</Button>
          )}
        </section>
      </Popover.Dropdown>
    </Popover>
  );
}
