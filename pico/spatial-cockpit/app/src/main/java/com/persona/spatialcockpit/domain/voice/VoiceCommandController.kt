package com.persona.spatialcockpit.domain.voice

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Bundle
import android.speech.RecognitionListener
import android.speech.RecognizerIntent
import android.speech.SpeechRecognizer
import androidx.core.content.ContextCompat
import java.util.Locale
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

data class VoiceCaptureState(
    val isListening: Boolean = false,
    val targetAgentId: String? = null,
    val partialTranscript: String = "",
    val lastResultTranscript: String = "",
    val statusHint: String = "点击麦克风或使用战术语音预设向 Agent 下令"
)

class VoiceCommandController {
    private val _state = MutableStateFlow(VoiceCaptureState())
    val state: StateFlow<VoiceCaptureState> = _state.asStateFlow()

    private var speechRecognizer: SpeechRecognizer? = null

    fun startListening(
        context: Context,
        targetAgentId: String?,
        onFinalTranscript: (agentId: String?, transcript: String) -> Unit
    ) {
        val hasMicPerm = ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.RECORD_AUDIO
        ) == PackageManager.PERMISSION_GRANTED
        val recognizerAvailable = runCatching {
            SpeechRecognizer.isRecognitionAvailable(context)
        }.getOrDefault(false)

        if (!hasMicPerm || !recognizerAvailable) {
            _state.value = VoiceCaptureState(
                isListening = false,
                targetAgentId = targetAgentId,
                statusHint = if (!hasMicPerm) {
                    "未授予麦克风权限（模拟器可直接点选下方模拟语音指令）"
                } else {
                    "当前模拟器无系统语音引擎，请使用下方一键模拟语音指令"
                }
            )
            return
        }

        stopListening()
        runCatching {
            val recognizer = SpeechRecognizer.createSpeechRecognizer(context)
            speechRecognizer = recognizer
            recognizer.setRecognitionListener(object : RecognitionListener {
                override fun onReadyForSpeech(params: Bundle?) {
                    _state.value = _state.value.copy(
                        isListening = true,
                        targetAgentId = targetAgentId,
                        partialTranscript = "",
                        statusHint = "正在聆听空间语音指令…"
                    )
                }

                override fun onBeginningOfSpeech() = Unit
                override fun onRmsChanged(rmsdB: Float) = Unit
                override fun onBufferReceived(buffer: ByteArray?) = Unit

                override fun onEndOfSpeech() {
                    _state.value = _state.value.copy(
                        isListening = false,
                        statusHint = "正在解析语音指令…"
                    )
                }

                override fun onError(error: Int) {
                    _state.value = _state.value.copy(
                        isListening = false,
                        statusHint = "语音识别结束（错误码 $error），可使用快捷语音预设"
                    )
                }

                override fun onResults(results: Bundle?) {
                    val matches = results?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                    val top = matches?.firstOrNull()?.trim().orEmpty()
                    _state.value = _state.value.copy(
                        isListening = false,
                        lastResultTranscript = top,
                        statusHint = if (top.isNotEmpty()) "已识别：「$top」" else "未捕获有效语音"
                    )
                    if (top.isNotEmpty()) {
                        onFinalTranscript(targetAgentId, top)
                    }
                }

                override fun onPartialResults(partialResults: Bundle?) {
                    val partial = partialResults
                        ?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                        ?.firstOrNull()
                        .orEmpty()
                    if (partial.isNotEmpty()) {
                        _state.value = _state.value.copy(partialTranscript = partial)
                    }
                }

                override fun onEvent(eventType: Int, params: Bundle?) = Unit
            })

            val intent = Intent(RecognizerIntent.ACTION_RECOGNIZE_SPEECH).apply {
                putExtra(
                    RecognizerIntent.EXTRA_LANGUAGE_MODEL,
                    RecognizerIntent.LANGUAGE_MODEL_FREE_FORM
                )
                putExtra(RecognizerIntent.EXTRA_LANGUAGE, Locale.SIMPLIFIED_CHINESE.toLanguageTag())
                putExtra(RecognizerIntent.EXTRA_PARTIAL_RESULTS, true)
            }
            recognizer.startListening(intent)
        }.onFailure { err ->
            _state.value = _state.value.copy(
                isListening = false,
                statusHint = "语音服务不可用（${err.message ?: "模拟器环境"}），请使用模拟语音胶囊"
            )
        }
    }

    fun injectSimulatedVoice(
        targetAgentId: String?,
        transcript: String,
        onFinalTranscript: (agentId: String?, transcript: String) -> Unit
    ) {
        _state.value = VoiceCaptureState(
            isListening = false,
            targetAgentId = targetAgentId,
            partialTranscript = "",
            lastResultTranscript = transcript,
            statusHint = "已注入空间语音：「$transcript」"
        )
        onFinalTranscript(targetAgentId, transcript)
    }

    fun stopListening() {
        runCatching {
            speechRecognizer?.stopListening()
            speechRecognizer?.destroy()
        }
        speechRecognizer = null
        if (_state.value.isListening) {
            _state.value = _state.value.copy(isListening = false, statusHint = "语音聆听已停止")
        }
    }
}
