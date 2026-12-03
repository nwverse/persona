// The packaged workspace installs its native draft writer before mounting the app.
type DraftWriter = (key: string, storage: Pick<Storage, "getItem"> | null) => void;
export let writeWindowDraft: DraftWriter | undefined;
export function setWindowDraftWriter(writer: DraftWriter | undefined): void { writeWindowDraft = writer; }
