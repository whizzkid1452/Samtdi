"use client";

import { Button } from "@mantine/core";
import { useEffect, useRef, useState } from "react";
import { api, describeError } from "../lib/api";
import type { components } from "../lib/api-types";
import { InlineError } from "./request-states";

type VersionSummary = components["schemas"]["NativeVersionSummary"];

export function NativeVersionSummary({ endpoint }: { endpoint: string }) {
  const [summary, setSummary] = useState<VersionSummary>();
  const [error, setError] = useState("");
  const [generating, setGenerating] = useState(false);
  const generation = useRef<AbortController | null>(null);

  useEffect(() => {
    const reader = new AbortController();

    api<VersionSummary>(endpoint, { signal: reader.signal })
      .then(setSummary)
      .catch((failure: unknown) => {
        if (!reader.signal.aborted) setError(describeError(failure));
      });

    return () => {
      reader.abort();
      generation.current?.abort();
    };
  }, [endpoint]);

  async function generateSummary() {
    if (generation.current) return;

    const request = new AbortController();
    generation.current = request;
    setError("");
    setGenerating(true);

    try {
      const result = await api<VersionSummary>(endpoint, { method: "POST", signal: request.signal });
      if (!request.signal.aborted) setSummary(result);
    } catch (failure) {
      if (!request.signal.aborted) setError(describeError(failure));
    } finally {
      generation.current = null;
      if (!request.signal.aborted) setGenerating(false);
    }
  }

  return <section aria-labelledby="native-version-summary-title">
    <div className="row spread wrap">
      <h3 id="native-version-summary-title">AI 변경 요약</h3>
      {summary?.can_generate && !summary.summary && <Button variant="light" size="sm"
        loading={generating} onClick={() => void generateSummary()}>요약 생성</Button>}
    </div>
    <div role="status">
      {generating && <p className="muted">변경 요약을 만드는 중</p>}
      {summary?.summary && <p>{summary.summary}</p>}
      {summary && !summary.summary && !summary.can_generate && <p className="muted">아직 저장된 요약이 없습니다.</p>}
      {!summary && !error && <p className="muted">변경 요약을 불러오는 중</p>}
    </div>
    {error && <InlineError message={error} />}
  </section>;
}
