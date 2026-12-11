"use client";

import { Button, Select } from "@mantine/core";
import { useRouter, useSearchParams } from "next/navigation";
import { useEffect, useState } from "react";
import { api, describeError } from "../lib/api";
import type { components } from "../lib/api-types";
import { projectHref } from "../lib/routes";
import { EmptyState, InlineError } from "./request-states";
import { NativeVersionSummary } from "./native-version-summary";
import { OpenInAyotbi } from "./open-in-ayotbi";

type History = components["schemas"]["NativeGitHistory"];

const dateFormat = new Intl.DateTimeFormat("ko-KR", { dateStyle: "medium", timeStyle: "short" });
const sizeFormat = new Intl.NumberFormat("ko-KR");

export function NativeVersions({ projectId }: { projectId: string }) {
  const search = useSearchParams();
  const branch = search.get("branch") ?? "";
  const commit = search.get("commit") ?? "";
  const [refreshCount, setRefreshCount] = useState(0);

  return <>
    <div className="row spread wrap">
      <h2>어엿비 버전</h2>
      <Button variant="default" size="sm" onClick={() => setRefreshCount((value) => value + 1)}>새로고침</Button>
    </div>
    <NativeVersionContent key={JSON.stringify([projectId, branch, commit, refreshCount])}
      projectId={projectId} branch={branch} commit={commit} />
  </>;
}

function NativeVersionContent({ projectId, branch, commit }: { projectId: string; branch: string; commit: string }) {
  const router = useRouter();
  const [history, setHistory] = useState<History>();
  const [error, setError] = useState("");
  const apiPath = "/v1/projects/" + encodeURIComponent(projectId) + "/native-versions";

  useEffect(() => {
    const controller = new AbortController();
    const query = new URLSearchParams({ branch, commit });

    api<History>(apiPath + "?" + query, { signal: controller.signal })
      .then(setHistory)
      .catch((failure: unknown) => {
        if (!controller.signal.aborted) setError(describeError(failure));
      });
    return () => controller.abort();
  }, [apiPath, branch, commit]);

  function selectVersion(nextBranch: string, nextCommit?: string) {
    const query = new URLSearchParams({ branch: nextBranch });
    if (nextCommit) query.set("commit", nextCommit);
    router.push(projectHref(projectId, "versions") + "?" + query);
  }

  if (error) return <InlineError message={error} />;
  if (!history) return <p role="status">버전을 불러오는 중</p>;

  const selectedBranch = history.branch;
  const selectedID = history.commit;
  const selectedCommit = history.commits.find(({ id }) => id === selectedID);

  return <>
    <details open={history.branches.length === 0}>
      <summary>어엿비 원격 연결 정보</summary>
      <dl>
        <dt>협업 서버</dt>
        <dd><code>{history.origin}</code></dd>
        <dt>프로젝트 ID</dt>
        <dd><code>{projectId}</code></dd>
        <dt>첫 원격 브랜치</dt>
        <dd><code>main</code></dd>
      </dl>
      <p className="muted">어엿비의 협업 계정에서 위 서버로 로그인하세요. 로컬 작업을 저장하고 커밋한 뒤, 원격 탭에 연결 정보를 입력하고 저장 버전을 밀어넣으세요.</p>
    </details>
    {!selectedBranch || !selectedID ? <EmptyState message="올라온 어엿비 버전이 없습니다. 프로젝트 소유자가 main에 첫 버전을 올릴 수 있습니다." /> :
      <>
        <div className="native-versions-controls">
          <Select label="브랜치" data={history.branches.map(({ name }) => name)} value={selectedBranch}
            allowDeselect={false} onChange={(value) => { if (value) selectVersion(value); }} />
          <Select label="커밋" data={history.commits.map(({ id, subject }) => ({ value: id, label: id.slice(0, 8) + " " + subject }))}
            value={selectedID} allowDeselect={false}
            onChange={(value) => { if (value) selectVersion(selectedBranch, value); }} />
        </div>
        <div className="row wrap native-version-actions">
          <OpenInAyotbi projectId={projectId} branch={selectedBranch} origin={history.origin} />
          <span className="muted">어엿비에서 <code>{selectedBranch}</code> 작업 공간을 바로 열어요.</span>
        </div>
        <NativeVersionSummary
          endpoint={apiPath + "/summary?" + new URLSearchParams({ branch: selectedBranch, commit: selectedID })}
        />
        <section aria-label="커밋 파일">
          <h3>파일</h3>
          {selectedCommit && <p className="muted"><time dateTime={selectedCommit.date}>
            {dateFormat.format(new Date(selectedCommit.date))}
          </time></p>}
          <ul className="resource-list">
            {history.files.map((file) => {
              const query = new URLSearchParams({ branch: selectedBranch, commit: selectedID, path: file.path });
              return <li className="row spread wrap" key={file.path}>
                <a className="native-version-file" href={apiPath + "/file?" + query} download>{file.path}</a>
                <span className="muted">{sizeFormat.format(file.size)} B</span>
              </li>;
            })}
          </ul>
        </section>
      </>}
  </>;
}
