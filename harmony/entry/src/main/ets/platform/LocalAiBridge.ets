import { common } from '@kit.AbilityKit';
import { preferences, relationalStore } from '@kit.ArkData';
import type { AsyncCallback, BusinessError, Callback } from '@kit.BasicServicesKit';
import { localChatModel, rag, retrieval } from '@kit.DataAugmentationKit';
import { textSearchImage } from '@kit.CoreVisionKit';
import type { ArchiveSearchHit } from '../core/OfflineArchiveSearch';
import type {
  LocalRagAnswer,
  LocalRagEngineKind,
  VisualIndexedImageEntry,
  VisualSearchHit,
  VisualVisionRawHit
} from '../core/LocalRagEngine';
import {
  RAG_MAX_PROMPT_BYTES,
  VISUAL_DEFAULT_SEARCH_LIMIT,
  assembleLocalRagPrompt,
  normalizeVisualQuery,
  rankVisualSearchHits,
  redactSecretsForLocalInference,
  synthesizeExtractiveAnswer,
  toAlphanumericVisionScope,
  truncateToUtf8Bytes,
  utf8ByteLength
} from '../core/LocalRagEngine';
import { ARCHIVE_DB_NAME } from './IndexedArchiveStore';

const VISION_PREFS_NAME: string = 'persona_local_ai_vision_v1';
const VISION_HUB_KEY_PREFIX: string = 'hub:';
const MAX_VISION_IMAGES_PER_HUB: number = 200;
const MAX_VISION_IMAGE_PATH_LEN: number = 128;
const LOCAL_AI_TIMEOUT_MS: number = 8000;

export interface LocalChatModelAdapterLike {
  init(): Promise<boolean>;
  chat(
    info: localChatModel.QuestionInfo,
    config: localChatModel.Config,
    callback: AsyncCallback<localChatModel.Answer>
  ): Promise<void>;
}

export interface RagKitAdapterLike {
  createRagSession(context: common.Context, config: rag.Config): Promise<rag.RagSession>;
}

export interface RetrievalKitAdapterLike {
  getRetriever(config: retrieval.RetrievalConfig): Promise<retrieval.Retriever>;
}

export interface TextSearchImageAdapterLike {
  init(): Promise<boolean>;
  insertImage(imagePath: string, scope: string): Promise<boolean>;
  search(query: string, scope: string, topKey?: number): Promise<VisualVisionRawHit[]>;
  deleteImage(imagePath: string, scope: string): Promise<boolean>;
  release(): Promise<boolean>;
}

export interface LocalAiAdaptersLike {
  readonly localChatModel?: LocalChatModelAdapterLike;
  readonly rag?: RagKitAdapterLike;
  readonly retrieval?: RetrievalKitAdapterLike;
  readonly textSearchImage?: TextSearchImageAdapterLike;
}

export interface LocalAiDiagnostics {
  readonly localChatModelSupported: boolean;
  readonly ragSupported: boolean;
  readonly retrievalSupported: boolean;
  readonly visionSearchSupported: boolean;
  readonly activeRagEngine: LocalRagEngineKind;
  readonly indexedImageCount: number;
  readonly lastError: string;
}

export interface IndexVisualImageInput {
  readonly imagePath: string;
  readonly sessionId: string;
  readonly machineId: string;
  readonly itemId: string;
  readonly title: string;
  readonly caption: string;
  readonly updatedAt?: number;
}

export interface AnswerFromArchiveOptions {
  readonly query: string;
  readonly hits: readonly ArchiveSearchHit[];
  readonly hubId: string;
  readonly managerId: string;
  readonly expectedEpoch?: number;
  readonly redactPrompt?: (prompt: string) => Promise<string>;
}

let testCapabilityProbe: ((syscap: string) => boolean) | undefined = undefined;
let testAdapters: LocalAiAdaptersLike | undefined = undefined;

export function setLocalAiCapabilityProbeForTest(probe?: (syscap: string) => boolean): void {
  testCapabilityProbe = probe;
}

export function setLocalAiAdaptersForTest(adapters?: LocalAiAdaptersLike): void {
  testAdapters = adapters;
}

function checkSysCap(syscap: string): boolean {
  if (testCapabilityProbe) {
    try {
      return testCapabilityProbe(syscap);
    } catch (_) {
      return false;
    }
  }
  try {
    return typeof canIUse === 'function' ? canIUse(syscap) : false;
  } catch (_) {
    return false;
  }
}

function errorSummary(error: Object | undefined | null): string {
  if (!error) return 'unknown_error';
  const rec = error as Record<string, Object>;
  const code = rec['code'];
  const msg = rec['message'];
  if (typeof code === 'number' && typeof msg === 'string' && msg) return `${code}:${msg}`;
  if (typeof msg === 'string' && msg) return msg;
  if (typeof code === 'number') return String(code);
  return 'local_ai_error';
}

function withTimeout<T>(work: Promise<T>, timeoutMs: number, label: string): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      reject(new Error(label));
    }, timeoutMs) as Object as number;

    work.then(
      (value: T) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolve(value);
      },
      (err: Object) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        reject(err as Error);
      }
    );
  });
}

class LocalModelRagBridge extends rag.ChatLLM {
  private readonly chatRunner: (prompt: string) => Promise<string>;
  private readonly cancelledIds: Set<number> = new Set();
  private seqId: number = 1;

  constructor(chatRunner: (prompt: string) => Promise<string>) {
    super();
    this.chatRunner = chatRunner;
  }

  async streamChat(query: string, callback: Callback<rag.LLMStreamAnswer>): Promise<rag.LLMRequestInfo> {
    const chatId = this.seqId++;
    if (this.seqId > 2147483640) this.seqId = 1;
    try {
      const text = await this.chatRunner(query);
      if (this.cancelledIds.has(chatId)) {
        this.cancelledIds.delete(chatId);
        return { chatId, status: rag.LLMRequestStatus.LLM_REQUEST_ERROR };
      }
      callback({ isFinished: true, chunk: text });
      return { chatId, status: rag.LLMRequestStatus.LLM_SUCCESS };
    } catch (_) {
      return { chatId, status: rag.LLMRequestStatus.LLM_REQUEST_ERROR };
    }
  }

  cancel(chatId: number): void {
    this.cancelledIds.add(chatId);
  }
}

export class LocalAiBridge {
  private context: common.Context | undefined;
  private prefs: preferences.Preferences | undefined;
  private manifestByHub: Map<string, VisualIndexedImageEntry[]> = new Map();
  private retiredHubs: Set<string> = new Set();
  private writeQueue: Promise<void> = Promise.resolve();
  private localChatInitialized: boolean = false;
  private visionInitialized: boolean = false;
  private nextQuestionIdValue: number = 1;
  private lastError: string = '';

  async initialize(context: common.Context): Promise<void> {
    this.context = context;
    if (this.prefs) return;
    try {
      const store = await preferences.getPreferences(context, VISION_PREFS_NAME);
      this.prefs = store;
      await this.loadManifestsFromPrefs(store);
    } catch (err) {
      this.lastError = errorSummary(err as Object);
    }
  }

  private async loadManifestsFromPrefs(store: preferences.Preferences): Promise<void> {
    try {
      const allObj = store.getAllSync() as Record<string, Object>;
      const keys = Object.keys(allObj);
      for (let i = 0; i < keys.length; i++) {
        const key = keys[i];
        if (!key.startsWith(VISION_HUB_KEY_PREFIX)) continue;
        const hubId = decodeURIComponent(key.slice(VISION_HUB_KEY_PREFIX.length));
        const raw = allObj[key];
        if (typeof raw !== 'string' || !raw) continue;
        const parsed = JSON.parse(raw) as Object;
        if (!Array.isArray(parsed)) continue;
        const entries: VisualIndexedImageEntry[] = [];
        for (let j = 0; j < parsed.length; j++) {
          const rec = parsed[j] as Record<string, Object>;
          const imagePath = typeof rec['imagePath'] === 'string' ? rec['imagePath'] as string : '';
          const scope = typeof rec['scope'] === 'string' ? rec['scope'] as string : '';
          const recHub = typeof rec['hubId'] === 'string' ? rec['hubId'] as string : hubId;
          const managerId = typeof rec['managerId'] === 'string' ? rec['managerId'] as string : '';
          if (!imagePath || !scope || recHub !== hubId) continue;
          entries.push({
            imagePath,
            scope,
            hubId: recHub,
            managerId,
            sessionId: typeof rec['sessionId'] === 'string' ? rec['sessionId'] as string : '',
            machineId: typeof rec['machineId'] === 'string' ? rec['machineId'] as string : '',
            itemId: typeof rec['itemId'] === 'string' ? rec['itemId'] as string : '',
            title: typeof rec['title'] === 'string' ? rec['title'] as string : '',
            caption: typeof rec['caption'] === 'string' ? rec['caption'] as string : '',
            updatedAt: typeof rec['updatedAt'] === 'number' ? rec['updatedAt'] as number : 0
          });
        }
        if (entries.length > 0) {
          this.manifestByHub.set(hubId, entries);
        }
      }
    } catch (_) {
      // Ignore corrupt manifest cache rather than blocking app boot.
    }
  }

  allowHub(hubId: string): void {
    const clean = (hubId || '').trim();
    if (!clean) return;
    this.retiredHubs.delete(clean);
  }

  private queueWork<T>(work: () => Promise<T>): Promise<T> {
    const next = this.writeQueue.then(work, work);
    this.writeQueue = next.then(() => {}, () => {});
    return next;
  }

  private nextQuestionId(): number {
    const id = this.nextQuestionIdValue;
    this.nextQuestionIdValue = (this.nextQuestionIdValue + 1) % 65535;
    if (this.nextQuestionIdValue < 0) this.nextQuestionIdValue = 1;
    return id;
  }

  private async callChatInit(): Promise<boolean> {
    if (testAdapters?.localChatModel) return await testAdapters.localChatModel.init();
    return await localChatModel.init();
  }

  private async callChatAsk(
    info: localChatModel.QuestionInfo,
    config: localChatModel.Config,
    callback: AsyncCallback<localChatModel.Answer>
  ): Promise<void> {
    if (testAdapters?.localChatModel) {
      await testAdapters.localChatModel.chat(info, config, callback);
      return;
    }
    await localChatModel.chat(info, config, callback);
  }

  private async callCreateRagSession(context: common.Context, config: rag.Config): Promise<rag.RagSession> {
    if (testAdapters?.rag) return await testAdapters.rag.createRagSession(context, config);
    return await rag.createRagSession(context, config);
  }

  private async callGetRetriever(config: retrieval.RetrievalConfig): Promise<retrieval.Retriever> {
    if (testAdapters?.retrieval) return await testAdapters.retrieval.getRetriever(config);
    return await retrieval.getRetriever(config);
  }

  private async callVisionInit(): Promise<boolean> {
    if (testAdapters?.textSearchImage) return await testAdapters.textSearchImage.init();
    return await textSearchImage.init();
  }

  private async callVisionInsert(imagePath: string, scope: string): Promise<boolean> {
    if (testAdapters?.textSearchImage) return await testAdapters.textSearchImage.insertImage(imagePath, scope);
    return await textSearchImage.insertImage(imagePath, scope);
  }

  private async callVisionSearch(query: string, scope: string, topKey?: number): Promise<VisualVisionRawHit[]> {
    if (testAdapters?.textSearchImage) return await testAdapters.textSearchImage.search(query, scope, topKey);
    const items = await textSearchImage.search(query, scope, topKey);
    return items.map((item: textSearchImage.ImageObject): VisualVisionRawHit => ({
      imagePath: item.imagePath,
      scope: item.scope,
      similarity: item.similarity
    }));
  }

  private async callVisionDelete(imagePath: string, scope: string): Promise<boolean> {
    if (testAdapters?.textSearchImage) return await testAdapters.textSearchImage.deleteImage(imagePath, scope);
    return await textSearchImage.deleteImage(imagePath, scope);
  }

  private async callVisionRelease(): Promise<boolean> {
    if (testAdapters?.textSearchImage) return await testAdapters.textSearchImage.release();
    return await textSearchImage.release();
  }

  isLocalChatModelSupported(): boolean {
    return checkSysCap('SystemCapability.DataAugmentation.LocalChatModel');
  }

  isRagSupported(): boolean {
    return checkSysCap('SystemCapability.DataAugmentation.RAG');
  }

  isRetrievalSupported(): boolean {
    return checkSysCap('SystemCapability.DataAugmentation.Retrieval');
  }

  isVisionSearchSupported(): boolean {
    return checkSysCap('SystemCapability.AI.Vision.VisionBase');
  }

  getDiagnostics(): LocalAiDiagnostics {
    const localChatSupported = this.isLocalChatModelSupported();
    const ragSupported = this.isRagSupported();
    const retrievalSupported = this.isRetrievalSupported();
    const visionSupported = this.isVisionSearchSupported();
    let activeRagEngine: LocalRagEngineKind = 'extractive_fallback';
    if (ragSupported && retrievalSupported && localChatSupported) {
      activeRagEngine = 'rag_kit';
    } else if (localChatSupported) {
      activeRagEngine = 'local_chat_model';
    }

    let indexedImageCount = 0;
    this.manifestByHub.forEach((entries: VisualIndexedImageEntry[]) => {
      indexedImageCount += entries.length;
    });

    return {
      localChatModelSupported: localChatSupported,
      ragSupported,
      retrievalSupported,
      visionSearchSupported: visionSupported,
      activeRagEngine,
      indexedImageCount,
      lastError: this.lastError
    };
  }

  async retrieveWithKit(query: string, scope: string, limit: number = 12): Promise<ArchiveSearchHit[]> {
    if (!this.isRetrievalSupported() || !this.context || !query.trim() || !scope) {
      return [];
    }
    try {
      const dbConfig: retrieval.DbConfig = {
        name: ARCHIVE_DB_NAME,
        securityLevel: relationalStore.SecurityLevel.S3
      };
      const retriever = await withTimeout(
        this.callGetRetriever({
          channelConfigs: [{
            channelType: retrieval.ChannelType.INVERTED_INDEX_DATABASE,
            context: this.context,
            dbConfig
          }]
        }),
        LOCAL_AI_TIMEOUT_MS,
        'retrieval_timeout'
      );
      const condition: retrieval.RetrievalCondition = {
        recallConditions: [{
          ftsTableName: 'archive_fts',
          fromClause: 'archive_fts',
          primaryKey: ['ref_id'],
          responseColumns: ['scope', 'kind', 'ref_id', 'chat_key', 'title', 'body'],
          filters: [{
            columns: ['scope'],
            operator: retrieval.Operator.OP_EQ,
            filterValue: scope
          }],
          deepSize: Math.max(1, limit)
        }],
        resultCount: Math.max(1, limit)
      };
      const records = await withTimeout(
        retriever.retrieveRdb(query, condition),
        LOCAL_AI_TIMEOUT_MS,
        'retrieval_query_timeout'
      );
      const rawRecords = (records as Object as Record<string, Object>)['records'];
      if (!Array.isArray(rawRecords)) return [];
      const hits: ArchiveSearchHit[] = [];
      for (let i = 0; i < rawRecords.length; i++) {
        const rec = rawRecords[i] as Record<string, Object>;
        const recScope = typeof rec['scope'] === 'string' ? rec['scope'] as string : '';
        if (recScope !== scope) continue;
        const kindRaw = typeof rec['kind'] === 'string' ? rec['kind'] as string : 'message';
        const kind = kindRaw === 'conversation' || kindRaw === 'knowledge' ? kindRaw : 'message';
        const body = typeof rec['body'] === 'string' ? rec['body'] as string : '';
        const title = typeof rec['title'] === 'string' ? rec['title'] as string : '';
        hits.push({
          scope: recScope,
          kind,
          refId: typeof rec['ref_id'] === 'string' ? rec['ref_id'] as string : String(i),
          chatKey: typeof rec['chat_key'] === 'string' ? rec['chat_key'] as string : '',
          title,
          body,
          timestamp: 0,
          score: typeof rec['score'] === 'number' ? rec['score'] as number : 1,
          snippet: body.slice(0, 140),
          ranges: []
        });
      }
      return hits;
    } catch (err) {
      this.lastError = errorSummary(err as Object);
      return [];
    }
  }

  private async ensureLocalChatModelReady(): Promise<boolean> {
    if (!this.isLocalChatModelSupported()) return false;
    if (this.localChatInitialized) return true;
    try {
      const ok = await withTimeout(this.callChatInit(), LOCAL_AI_TIMEOUT_MS, 'local_chat_init_timeout');
      this.localChatInitialized = !!ok;
      return this.localChatInitialized;
    } catch (err) {
      this.lastError = errorSummary(err as Object);
      this.localChatInitialized = false;
      return false;
    }
  }

  private async invokeLocalChatModel(prompt: string): Promise<string> {
    const ready = await this.ensureLocalChatModelReady();
    if (!ready) throw new Error('local_chat_unavailable');
    const boundedPrompt = utf8ByteLength(prompt) > RAG_MAX_PROMPT_BYTES
      ? truncateToUtf8Bytes(prompt, RAG_MAX_PROMPT_BYTES)
      : prompt;
    const questionId = this.nextQuestionId();

    return await withTimeout(
      new Promise<string>((resolve, reject) => {
        let settled = false;
        let buffer = '';
        const doneResolve = (text: string): void => {
          if (settled) return;
          settled = true;
          resolve(text);
        };
        const doneReject = (err: Error): void => {
          if (settled) return;
          settled = true;
          reject(err);
        };

        this.callChatAsk(
          { questionId, content: boundedPrompt },
          { isStream: false },
          (err: BusinessError, answer: localChatModel.Answer) => {
            if (err) {
              doneReject(new Error(errorSummary(err as Object)));
              return;
            }
            if (answer && typeof answer.content === 'string') {
              buffer += answer.content;
            }
            if (!answer || answer.isFinished) {
              doneResolve(buffer.trim());
            }
          }
        ).catch((err: Object) => {
          doneReject(new Error(errorSummary(err)));
        });
      }),
      LOCAL_AI_TIMEOUT_MS,
      'local_chat_timeout'
    );
  }

  private async invokeRagSession(prompt: string, scope: string): Promise<string> {
    if (!this.isRagSupported() || !this.isRetrievalSupported() || !this.isLocalChatModelSupported() || !this.context) {
      throw new Error('rag_kit_unavailable');
    }
    const llm = new LocalModelRagBridge((q: string): Promise<string> => this.invokeLocalChatModel(q));
    const dbConfig: retrieval.DbConfig = {
      name: ARCHIVE_DB_NAME,
      securityLevel: relationalStore.SecurityLevel.S3
    };
    const config: rag.Config = {
      llm,
      retrievalConfig: {
        channelConfigs: [{
          channelType: retrieval.ChannelType.INVERTED_INDEX_DATABASE,
          context: this.context,
          dbConfig
        }]
      },
      retrievalCondition: {
        recallConditions: [{
          ftsTableName: 'archive_fts',
          fromClause: 'archive_fts',
          primaryKey: ['ref_id'],
          responseColumns: ['scope', 'kind', 'ref_id', 'chat_key', 'title', 'body'],
          filters: [{
            columns: ['scope'],
            operator: retrieval.Operator.OP_EQ,
            filterValue: scope
          }],
          deepSize: 8
        }],
        resultCount: 5
      }
    };

    const session = await withTimeout(
      this.callCreateRagSession(this.context, config),
      LOCAL_AI_TIMEOUT_MS,
      'rag_create_timeout'
    );
    try {
      const question = truncateToUtf8Bytes(prompt, 1000);
      return await withTimeout(
        new Promise<string>((resolve, reject) => {
          let settled = false;
          let answerBuf = '';
          session.streamRun(
            question,
            { answerTypes: [rag.StreamType.ANSWER] },
            (err: BusinessError, stream: rag.Stream) => {
              if (err) {
                if (!settled) {
                  settled = true;
                  reject(new Error(errorSummary(err as Object)));
                }
                return;
              }
              if (stream && stream.type === rag.StreamType.ANSWER && stream.answer && typeof stream.answer.chunk === 'string') {
                answerBuf += stream.answer.chunk;
              }
              if (stream && stream.isFinished && !settled) {
                settled = true;
                resolve(answerBuf.trim());
              }
            }
          ).catch((err: Object) => {
            if (!settled) {
              settled = true;
              reject(new Error(errorSummary(err)));
            }
          });
        }),
        LOCAL_AI_TIMEOUT_MS,
        'rag_stream_timeout'
      );
    } finally {
      try {
        await session.close();
      } catch (_) {}
    }
  }

  async answerFromArchive(options: AnswerFromArchiveOptions): Promise<LocalRagAnswer> {
    const queryClean = (options.query || '').trim();
    const assembled = assembleLocalRagPrompt({
      query: queryClean,
      hits: options.hits,
      hubId: options.hubId,
      managerId: options.managerId,
      expectedEpoch: options.expectedEpoch,
      maxBytes: RAG_MAX_PROMPT_BYTES,
      scrubSecrets: true
    });

    if (!queryClean || assembled.citations.length === 0) {
      return synthesizeExtractiveAnswer({
        query: queryClean,
        hits: options.hits,
        hubId: options.hubId,
        managerId: options.managerId,
        expectedEpoch: options.expectedEpoch,
        maxBytes: RAG_MAX_PROMPT_BYTES,
        scrubSecrets: true
      });
    }

    let finalPrompt = assembled.prompt;
    if (options.redactPrompt) {
      try {
        const extraRedacted = await options.redactPrompt(finalPrompt);
        if (extraRedacted) {
          finalPrompt = utf8ByteLength(extraRedacted) > RAG_MAX_PROMPT_BYTES
            ? truncateToUtf8Bytes(extraRedacted, RAG_MAX_PROMPT_BYTES)
            : extraRedacted;
        }
      } catch (_) {}
    }

    const firstScope = assembled.citations[0].scope;

    if (this.isRagSupported() && this.isRetrievalSupported() && this.isLocalChatModelSupported() && this.context) {
      try {
        const ragText = await this.invokeRagSession(finalPrompt, firstScope);
        if (ragText) {
          const cleanOut = redactSecretsForLocalInference(ragText).redactedText;
          this.lastError = '';
          return {
            query: queryClean,
            answer: cleanOut,
            engine: 'rag_kit',
            citations: assembled.citations,
            promptBytes: utf8ByteLength(finalPrompt),
            redactionCount: assembled.redactionCount,
            rejectedCrossScopeCount: assembled.rejectedCrossScopeCount,
            truncated: assembled.truncated
          };
        }
      } catch (err) {
        this.lastError = errorSummary(err as Object);
      }
    }

    if (this.isLocalChatModelSupported()) {
      try {
        const modelText = await this.invokeLocalChatModel(finalPrompt);
        if (modelText) {
          const cleanOut = redactSecretsForLocalInference(modelText).redactedText;
          this.lastError = '';
          return {
            query: queryClean,
            answer: cleanOut,
            engine: 'local_chat_model',
            citations: assembled.citations,
            promptBytes: utf8ByteLength(finalPrompt),
            redactionCount: assembled.redactionCount,
            rejectedCrossScopeCount: assembled.rejectedCrossScopeCount,
            truncated: assembled.truncated
          };
        }
      } catch (err) {
        this.lastError = errorSummary(err as Object);
      }
    }

    return synthesizeExtractiveAnswer({
      query: queryClean,
      hits: options.hits,
      hubId: options.hubId,
      managerId: options.managerId,
      expectedEpoch: options.expectedEpoch,
      maxBytes: RAG_MAX_PROMPT_BYTES,
      scrubSecrets: true
    });
  }

  private async ensureVisionReady(): Promise<boolean> {
    if (!this.isVisionSearchSupported()) return false;
    if (this.visionInitialized) return true;
    try {
      const ok = await withTimeout(this.callVisionInit(), LOCAL_AI_TIMEOUT_MS, 'vision_init_timeout');
      this.visionInitialized = !!ok;
      return this.visionInitialized;
    } catch (err) {
      this.lastError = errorSummary(err as Object);
      this.visionInitialized = false;
      return false;
    }
  }

  private async persistHubManifest(hubId: string): Promise<void> {
    if (!this.prefs) return;
    const key = VISION_HUB_KEY_PREFIX + encodeURIComponent(hubId);
    const list = this.manifestByHub.get(hubId);
    try {
      if (!list || list.length === 0) {
        this.prefs.deleteSync(key);
      } else {
        this.prefs.putSync(key, JSON.stringify(list));
      }
      await this.prefs.flush();
    } catch (_) {}
  }

  async indexImage(hubId: string, managerId: string, input: IndexVisualImageInput): Promise<boolean> {
    const cleanHub = (hubId || '').trim();
    const cleanMgr = (managerId || '').trim();
    const imagePath = (input.imagePath || '').trim();
    if (!cleanHub || !imagePath || this.retiredHubs.has(cleanHub)) return false;

    const scope = toAlphanumericVisionScope(cleanHub, cleanMgr);
    const entry: VisualIndexedImageEntry = {
      imagePath,
      scope,
      hubId: cleanHub,
      managerId: cleanMgr,
      sessionId: input.sessionId || '',
      machineId: input.machineId || '',
      itemId: input.itemId || '',
      title: input.title || '',
      caption: input.caption || '',
      updatedAt: typeof input.updatedAt === 'number' && Number.isFinite(input.updatedAt) ? Math.floor(input.updatedAt) : Date.now()
    };

    const evicted: VisualIndexedImageEntry[] = [];
    await this.queueWork(async (): Promise<void> => {
      if (this.retiredHubs.has(cleanHub)) return;
      const existing = (this.manifestByHub.get(cleanHub) || []).filter((item: VisualIndexedImageEntry) => item.imagePath !== imagePath);
      existing.push(entry);
      existing.sort((a: VisualIndexedImageEntry, b: VisualIndexedImageEntry) => a.updatedAt - b.updatedAt);
      while (existing.length > MAX_VISION_IMAGES_PER_HUB) {
        const oldest = existing.shift();
        if (oldest) evicted.push(oldest);
      }
      this.manifestByHub.set(cleanHub, existing);
      await this.persistHubManifest(cleanHub);
    });

    if (this.retiredHubs.has(cleanHub)) return false;

    let visionIndexed = false;
    if (this.isVisionSearchSupported() && imagePath.length >= 1 && imagePath.length <= MAX_VISION_IMAGE_PATH_LEN) {
      const ready = await this.ensureVisionReady();
      if (ready) {
        for (let i = 0; i < evicted.length; i++) {
          const old = evicted[i];
          if (old.imagePath.length >= 1 && old.imagePath.length <= MAX_VISION_IMAGE_PATH_LEN) {
            try {
              await this.callVisionDelete(old.imagePath, old.scope);
            } catch (_) {}
          }
        }
        try {
          visionIndexed = await withTimeout(
            this.callVisionInsert(imagePath, scope),
            LOCAL_AI_TIMEOUT_MS,
            'vision_insert_timeout'
          );
        } catch (err) {
          this.lastError = errorSummary(err as Object);
          visionIndexed = false;
        }
      }
    }

    return visionIndexed || !this.retiredHubs.has(cleanHub);
  }

  async searchImages(
    hubId: string,
    managerId: string,
    query: string,
    limit: number = VISUAL_DEFAULT_SEARCH_LIMIT
  ): Promise<VisualSearchHit[]> {
    const cleanHub = (hubId || '').trim();
    const cleanMgr = (managerId || '').trim();
    const normalized = normalizeVisualQuery(query);
    if (!cleanHub || !normalized || this.retiredHubs.has(cleanHub)) return [];

    const scope = toAlphanumericVisionScope(cleanHub, cleanMgr);
    const manifestEntries = (this.manifestByHub.get(cleanHub) || []).slice();
    let visionHits: VisualVisionRawHit[] = [];

    if (this.isVisionSearchSupported()) {
      try {
        const ready = await this.ensureVisionReady();
        if (ready && !this.retiredHubs.has(cleanHub)) {
          const topKey = Math.min(100, Math.max(1, Math.floor(limit)));
          const rawHits = await withTimeout(
            this.callVisionSearch(normalized, scope, topKey),
            LOCAL_AI_TIMEOUT_MS,
            'vision_search_timeout'
          );
          if (Array.isArray(rawHits)) {
            visionHits = rawHits;
          }
        }
      } catch (err) {
        this.lastError = errorSummary(err as Object);
      }
    }

    if (this.retiredHubs.has(cleanHub)) return [];

    return rankVisualSearchHits({
      query: normalized,
      visionHits,
      manifestEntries,
      hubId: cleanHub,
      managerId: cleanMgr,
      limit
    });
  }

  /**
   * Purges ONLY the target hub's indexed images via per-entry `deleteImage(imagePath, scope)`.
   * NEVER calls `textSearchImage.clearData()` so sibling hubs remain completely isolated.
   */
  async purgeHub(hubId: string): Promise<void> {
    const cleanHub = (hubId || '').trim();
    if (!cleanHub) return;
    this.retiredHubs.add(cleanHub);

    let entriesToDelete: VisualIndexedImageEntry[] = [];
    await this.queueWork(async (): Promise<void> => {
      entriesToDelete = (this.manifestByHub.get(cleanHub) || []).slice();
      this.manifestByHub.delete(cleanHub);
      await this.persistHubManifest(cleanHub);
    });

    if (entriesToDelete.length === 0 || !this.isVisionSearchSupported()) {
      return;
    }

    const ready = await this.ensureVisionReady();
    if (!ready) return;

    for (let i = 0; i < entriesToDelete.length; i++) {
      const entry = entriesToDelete[i];
      if (!entry.imagePath || entry.imagePath.length > MAX_VISION_IMAGE_PATH_LEN || !entry.scope) continue;
      try {
        await this.callVisionDelete(entry.imagePath, entry.scope);
      } catch (err) {
        this.lastError = errorSummary(err as Object);
      }
    }
  }

  async release(): Promise<void> {
    await this.writeQueue;
    if (this.visionInitialized && this.isVisionSearchSupported()) {
      try {
        await this.callVisionRelease();
      } catch (_) {}
    }
    this.visionInitialized = false;
    this.localChatInitialized = false;
  }
}
