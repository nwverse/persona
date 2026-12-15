import { useEffect, useReducer, useState } from "react";
import { loadAgyProfiles, type AgyProfilesResponse } from "./agy-profiles";
import { errorText } from "./api";

export function useAgyProfiles(mid: string, online: boolean) {
  const [revision, retry] = useReducer(value => value + 1, 0);
  const [snapshot, setSnapshot] = useState<{ mid: string; data?: AgyProfilesResponse; error?: string; loading?: boolean }>();
  useEffect(() => {
    if (!mid || !online) return;
    const controller = new AbortController();
    setSnapshot(previous => ({ mid, loading: true, data: previous?.mid === mid ? previous.data : undefined }));
    void loadAgyProfiles(mid, controller.signal).then(data => {
      if (!controller.signal.aborted) setSnapshot({ mid, data });
    }, error => {
      if (!controller.signal.aborted) setSnapshot(previous => ({ mid, data: previous?.data, error: errorText(error) }));
    });
    return () => controller.abort();
  }, [mid, online, revision]);
  return { ...(snapshot?.mid === mid ? snapshot : undefined), retry, setSnapshot };
}
