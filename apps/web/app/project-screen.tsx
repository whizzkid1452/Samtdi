"use client";

import { Alert, Badge, Button, Popover, Select, TextInput } from "@mantine/core";
import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";
import { useEffect, useState, type FormEvent } from "react";
import { api, describeError } from "../lib/api";
import type { components } from "../lib/api-types";
import { projectHref, taskHref, type ProjectTab } from "../lib/routes";
import { MediaDetail, MediaLibrary } from "./media-library";
import { NativeVersions } from "./native-versions";
import { MergeRequestDetail, MergeRequests } from "./merge-requests";
import { ConfirmAction, type Confirmation } from "./confirm-action";
import { ProjectMembers, ProjectRoleBadge } from "./project-members";
import { ProjectProtection } from "./project-protection";
import { TaskBoard, TaskDetail } from "./task-board";
import { ProjectActivity } from "./workspace-activity";
import { useWorkspace, type Project } from "./workspace";
import { ProjectWorkspaceLink } from "./workspace-manager";
import { TaskStatusBadge } from "./task-status-badge";
import { EmptyState, InlineError } from "./request-states";

const tabs = [
  ["media", "음원"], ["versions", "버전"], ["reviews", "합치기 요청"], ["tasks", "작업"], ["activity", "활동"], ["settings", "설정"],
] as const;

export function ProjectIndex() {
  const { projects, refreshProjects, teams, teamsEnabled } = useWorkspace();
  const router = useRouter();
  const query = useSearchParams();
  const selectedWorkspace = query.get("workspace") ?? "";
  const guestWorkspace = teams.find(({ id }) => id === selectedWorkspace)?.guest === true;
  const [search, setSearch] = useState("");
  const showArchived = query.get("archived") === "true";
  const availableTeams = teams.filter(({ active, can_create }) => active && can_create);
  const [creating, setCreating] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const visible = projects.filter((project) => (!selectedWorkspace || (selectedWorkspace === "shared" ? !teams.some(({ id }) => id === project.workspace_id) : project.workspace_id === selectedWorkspace)) && Boolean(project.archived_at) === showArchived && project.title.toLowerCase().includes(search.trim().toLowerCase()))
    .sort((left, right) => (right.updated_at ?? "").localeCompare(left.updated_at ?? ""));

  function showProjects(archived: boolean) {
    const params = new URLSearchParams(query);
    if (archived) params.set("archived", "true");
    else params.delete("archived");
    router.push("/projects" + (params.size ? "?" + params : ""));
  }

  async function createProject(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const title = form.get("title");
    const workspace_id = form.get("workspace_id") ?? undefined;

    setSaving(true);
    setError("");
    try {
      const created = await api<Project>("/v1/projects", { method: "POST", body: JSON.stringify({ title, workspace_id }) });
      await refreshProjects();
      router.push(projectHref(created.id));
    } catch (cause) {
      setError(describeError(cause));
    } finally {
      setSaving(false);
    }
  }

  return <main className="main-content project-home">
    <div className="row spread wrap section-header">
      <h1>{guestWorkspace ? "초대받은 프로젝트" : "프로젝트"}</h1>
      {!guestWorkspace && !creating && <Button disabled={teamsEnabled && !availableTeams.length} onClick={() => setCreating(true)}>새 프로젝트</Button>}
    </div>
    {!guestWorkspace && creating && <form className="panel row wrap" onSubmit={createProject}>
      <TextInput label="프로젝트 이름" name="title" maxLength={160} required />
      {teamsEnabled && <Select label="작업공간" name="workspace_id" searchable required allowDeselect={false}
        defaultValue={availableTeams.find(({ id }) => id === selectedWorkspace)?.id ?? availableTeams[0]?.id}
        data={availableTeams.map(({ id, name }) => ({ value: id, label: name }))} />}
      <Button type="submit" loading={saving}>프로젝트 만들기</Button>
      <Button type="button" variant="default" disabled={saving} onClick={() => setCreating(false)}>취소</Button>
    </form>}
    {error && <InlineError message={error} />}
    <div className="row spread wrap project-home-toolbar">
      <div className="row" role="group" aria-label="프로젝트 상태">
        <Button variant={showArchived ? "default" : "light"} aria-pressed={!showArchived} onClick={() => showProjects(false)}>활성</Button>
        <Button variant={showArchived ? "light" : "default"} aria-pressed={showArchived} onClick={() => showProjects(true)}>보관</Button>
      </div>
      <TextInput type="search" aria-label="프로젝트 검색" placeholder="프로젝트 검색" value={search}
        onChange={(event) => setSearch(event.currentTarget.value)} />
    </div>
    <ul className="project-card-grid">
      {visible.map((project) => {
        const workspace = teams.find(({ id }) => id === project.workspace_id);
        const tone = parseInt(project.id.slice(-2), 16) % 3;

        return <li key={project.id}>
          <Link className="project-card-link" href={projectHref(project.id)}>
            <div className={"project-card-cover cover-tone-" + tone} aria-hidden="true"><i /><i /><i /></div>
            <div className="project-card-details">
              <h2>{project.title}</h2>
              <p className="muted">{workspace?.name ?? "공유 프로젝트"}</p>
              <div className="row spread wrap">
                <ProjectRoleBadge role={project.role} />
                {project.updated_at && <time className="muted" dateTime={project.updated_at}>{projectDate.format(new Date(project.updated_at))}</time>}
              </div>
            </div>
          </Link>
        </li>;
      })}
    </ul>
    {visible.length === 0 && (
      <EmptyState message={search || showArchived ? "조건에 맞는 프로젝트가 없습니다." : guestWorkspace ? "열 수 있는 프로젝트가 없습니다." : "새 프로젝트를 만들어 음원을 공유하세요."} />
    )}
    {!showArchived && <ProjectHomeTasks projects={visible} />}
  </main>;
}

const projectDate = new Intl.DateTimeFormat("ko-KR", { dateStyle: "medium", timeZone: "Asia/Seoul" });
type DashboardTask = components["schemas"]["Dashboard"]["tasks"][number];

function ProjectHomeTasks({ projects }: { projects: Project[] }) {
  const [tasks, setTasks] = useState<DashboardTask[]>();
  const [error, setError] = useState("");

  useEffect(() => {
    const request = new AbortController();

    api<components["schemas"]["Dashboard"]>("/v1/dashboard?filter=assigned", { signal: request.signal })
      .then(({ tasks }) => { if (!request.signal.aborted) setTasks(tasks); })
      .catch((cause) => { if (!request.signal.aborted) setError(describeError(cause)); });

    return () => request.abort();
  }, []);

  const visible = tasks?.filter((task) => projects.some(({ id }) => id === task.project_id)).slice(0, 3);

  return <section className="project-home-work" aria-label="내 작업 요약">
    <div className="row spread wrap"><h2>내 작업</h2><Link href="/work">내 작업 모두 보기</Link></div>
    {error && <InlineError message={error} />}
    {!error && !visible && <p role="status">작업을 불러오는 중</p>}
    {visible?.length === 0 && <EmptyState message="담당한 작업이 없습니다." />}
    {visible && visible.length > 0 && <ul className="resource-list">
      {visible.map((task) => <li className="row spread wrap" key={task.id}>
        <Link href={taskHref(task.project_id, task.id)}>{task.title}</Link>
        <span className="muted">{task.project_title}</span>
        {task.due_on && <time dateTime={task.due_on}>{task.due_on}</time>}
        <TaskStatusBadge status={task.status} />
      </li>)}
    </ul>}
  </section>;
}

function ProjectSwitcher({ projects, projectId, tab }: { projects: Project[]; projectId: string; tab: ProjectTab }) {
  const [opened, setOpened] = useState(false);
  const [search, setSearch] = useState("");
  const query = search.trim().toLocaleLowerCase("ko-KR");
  const visible = projects.filter(({ id, title, archived_at }) =>
    (!archived_at || id === projectId) && title.toLocaleLowerCase("ko-KR").includes(query));

  function changeOpened(value: boolean) {
    setOpened(value);
    if (!value) setSearch("");
  }

  return (
    <Popover opened={opened} onChange={changeOpened} onDismiss={() => changeOpened(false)}
      trapFocus returnFocus position="bottom-start" width="min(22rem, calc(100vw - 2rem))" shadow="sm">
      <Popover.Target><Button variant="default" size="sm" onClick={() => changeOpened(!opened)}>프로젝트 전환</Button></Popover.Target>
      <Popover.Dropdown>
        <TextInput aria-label="프로젝트 검색" placeholder="프로젝트 검색" data-autofocus value={search}
          onChange={(event) => setSearch(event.currentTarget.value)} />
        {visible.length === 0 && <p className="muted">일치하는 프로젝트가 없습니다.</p>}
        <ul className="clean-list project-switcher-list">
          {visible.map(({ id, title }) => (
            <li key={id}>
              <Link href={projectHref(id, tab)} aria-current={id === projectId ? "page" : undefined}
                onNavigate={() => changeOpened(false)}>{title}</Link>
            </li>
          ))}
        </ul>
      </Popover.Dropdown>
    </Popover>
  );
}

export function ProjectScreen({ projectId, tab, itemId, versionId, taskId, reviewId }: {
  projectId: string; tab: ProjectTab; itemId?: string; versionId?: string; taskId?: string; reviewId?: string;
}) {
  const { projects, session } = useWorkspace();
  const query = useSearchParams();
  const project = projects.find(({ id }) => id === projectId);
  const at = query.get("at");
  const [boardRevision, setBoardRevision] = useState(0);

  if (!project) return <main className="main-content">
    <h1>프로젝트를 열 수 없습니다</h1>
    <p className="muted">접근 권한이나 링크를 확인해 주세요.</p>
    <Link href="/projects">프로젝트 목록</Link>
  </main>;

  return <>
    <div className="project-header">
      <div className="project-header-inner">
        <div className="row wrap project-title">
          <ProjectSwitcher projects={projects} projectId={projectId} tab={tab} />
          <h1>{project.title}</h1>
          <Badge variant="light" color="gray" tt="none">{project.archived_at ? "보관됨" : "비공개"}</Badge>
        </div>
        <nav className="project-tabs" aria-label="프로젝트 탭">
          {tabs.map(([value, label]) => (
            <Button component={Link} variant="subtle" radius={0} key={value} href={projectHref(projectId, value)}
              aria-current={tab === value ? "page" : undefined}>{label}</Button>
          ))}
        </nav>
      </div>
    </div>
    <main className="main-content">
      {project.archived_at && <Alert color="gray" role="status">보관된 프로젝트입니다. 기존 내용을 열 수 있습니다.</Alert>}
      {tab === "media" && (itemId ?
        <MediaDetail key={projectId + ":" + itemId + ":" + (versionId ?? "")} project={project} itemId={itemId} versionId={versionId}
          accountId={session.account_id} initialNote={query.get("note") ?? undefined} initialAt={at === null ? undefined : Number(at)} /> :
        <MediaLibrary key={projectId + ":" + query.toString()} project={project} />)}
      {tab === "versions" && <NativeVersions projectId={projectId} />}
      {tab === "reviews" && (reviewId ?
        <MergeRequestDetail key={projectId + ":" + reviewId} project={project} reviewId={reviewId} accountId={session.account_id} /> :
        <MergeRequests key={projectId} project={project} accountId={session.account_id} />)}
      {tab === "tasks" && <>
        <TaskBoard key={projectId + ":" + query.toString() + ":" + boardRevision} project={project}
          initialNote={taskId ? undefined : query.get("task_note") ?? undefined} />
        {taskId && <TaskDetail key={projectId + ":" + taskId} project={project} taskId={taskId}
          changed={() => setBoardRevision((value) => value + 1)} />}
      </>}
      {tab === "activity" && <ProjectActivity key={projectId} projectId={projectId} />}
      {tab === "settings" && <ProjectSettings key={projectId} project={project} />}
    </main>
  </>;
}

function ProjectSettings({ project }: { project: Project }) {
  const { refreshProjects } = useWorkspace();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");
  const [confirmation, setConfirmation] = useState<Confirmation>();
  const [protectionRevision, setProtectionRevision] = useState(0);

  async function changeArchive(archived: boolean) {
    setBusy(true);
    setError("");
    setMessage("");
    try {
      await api("/v1/projects/" + project.id + "/archive", { method: "PATCH", body: JSON.stringify({ archived }) });
      await refreshProjects();
      setMessage(archived ? "프로젝트를 보관했습니다." : "프로젝트를 복원했습니다.");
      return true;
    } catch (cause) {
      setError(describeError(cause));
      return false;
    } finally {
      setBusy(false);
    }
  }

  return <div className="project-settings-layout">
    <div className="project-settings-people">
      <ProjectMembers project={project} protectionChanged={() => setProtectionRevision((value) => value + 1)} />
      <ProjectProtection project={project} revision={protectionRevision} />
    </div>
    <div className="project-settings-management">
    <ProjectWorkspaceLink key={project.id + ":" + project.workspace_id} project={project} />
    <section className="panel" aria-label="협업 데이터 반출">
      <h2>협업 데이터 반출</h2>
      <p className="muted">프로젝트의 피드백과 작업 기록을 내려받을 수 있습니다.</p>
      <div className="row wrap">
        <Button component="a" variant="default" href={"/v1/projects/" + project.id + "/export/json"}>JSON 다운로드</Button>
        <Button component="a" variant="default" href={"/v1/projects/" + project.id + "/export/csv"}>CSV 다운로드</Button>
      </div>
    </section>
    {project.role === "owner" && <section className="panel">
      <h2>프로젝트 보관</h2>
      {error && <InlineError message={error} />}
      {message && <p role="status">{message}</p>}
      <Button variant={project.archived_at ? "default" : "outline"} color={project.archived_at ? "gray" : "red"} loading={busy} onClick={(event) => {
        const archived = !project.archived_at;
        const label = archived ? "보관" : "복원";
        setConfirmation({
          title: "프로젝트 " + label,
          description: project.title + " 프로젝트를 " + label + "할까요?",
          label,
          trigger: event.currentTarget,
          run: () => changeArchive(archived),
        });
      }}>{project.archived_at ? "프로젝트 복원" : "프로젝트 보관"}</Button>
      {confirmation && <ConfirmAction confirmation={confirmation} actionError={error} close={() => setConfirmation(undefined)} />}
    </section>}
    </div>
  </div>;
}
