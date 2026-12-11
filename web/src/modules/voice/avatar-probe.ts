// WebCodecs capability probe for the live talking-head avatar (docs/assistant/voice.md 5.13).
// `start.avatar` is offered only when this browser can decode both H.264 Annex-B (VideoDecoder without `description`)
// and Opus (AudioDecoder, 48 kHz mono). On insecure contexts or browsers without both decoders, nothing changes.

export interface AvatarProbeEnv {
  secure: boolean;
  videoDecoder?: { isConfigSupported(config: VideoDecoderConfig): Promise<{ supported?: boolean }> };
  audioDecoder?: { isConfigSupported(config: AudioDecoderConfig): Promise<{ supported?: boolean }> };
  hasChunks?: boolean;
}

/** Annex-B H.264 Constrained Baseline configs (no `description` => Annex-B in WebCodecs). */
export const AVATAR_H264_PROBE_CONFIGS: readonly VideoDecoderConfig[] = [
  { codec: "avc1.42E01F", hardwareAcceleration: "no-preference", optimizeForLatency: true },
  { codec: "avc1.42001E", hardwareAcceleration: "no-preference", optimizeForLatency: true },
];

/** RFC 7587 Opus 48 kHz mono config matching the hub relay. */
export const AVATAR_OPUS_PROBE_CONFIG: AudioDecoderConfig = {
  codec: "opus",
  sampleRate: 48000,
  numberOfChannels: 1,
};

function defaultProbeEnv(): AvatarProbeEnv {
  return {
    secure: typeof isSecureContext === "boolean" ? isSecureContext : false,
    videoDecoder: typeof VideoDecoder !== "undefined" && typeof VideoDecoder.isConfigSupported === "function" ? VideoDecoder : undefined,
    audioDecoder: typeof AudioDecoder !== "undefined" && typeof AudioDecoder.isConfigSupported === "function" ? AudioDecoder : undefined,
    hasChunks: typeof EncodedVideoChunk !== "undefined" && typeof EncodedAudioChunk !== "undefined",
  };
}

let cachedDefault: Promise<boolean> | null = null;

/** Checks whether the browser supports WebCodecs H.264 Annex-B video and Opus audio decoding. */
export function probeAvatarCodecs(env?: AvatarProbeEnv): Promise<boolean> {
  if (env) return runProbe(env);
  return (cachedDefault ??= runProbe(defaultProbeEnv()));
}

/** Clears the cached browser probe result (tests only). */
export function resetAvatarProbeCache(): void {
  cachedDefault = null;
}

async function runProbe(env: AvatarProbeEnv): Promise<boolean> {
  if (!env.secure || !env.videoDecoder || !env.audioDecoder || env.hasChunks === false) return false;
  let videoOk = false;
  for (const config of AVATAR_H264_PROBE_CONFIGS) {
    try {
      const res = await env.videoDecoder.isConfigSupported(config);
      if (res?.supported) {
        videoOk = true;
        break;
      }
    } catch {
      // try next profile/level
    }
  }
  if (!videoOk) return false;
  try {
    const audioRes = await env.audioDecoder.isConfigSupported(AVATAR_OPUS_PROBE_CONFIG);
    return audioRes?.supported === true;
  } catch {
    return false;
  }
}
