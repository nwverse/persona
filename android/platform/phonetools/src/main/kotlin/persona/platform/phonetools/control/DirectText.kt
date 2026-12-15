package persona.platform.phonetools.control

import android.annotation.TargetApi
import android.os.Build
import android.text.InputType
import android.view.Display
import android.view.accessibility.AccessibilityNodeInfo
import android.view.accessibility.AccessibilityWindowInfo
import android.view.inputmethod.EditorInfo
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.lang.ref.WeakReference

// Never retain an InputConnection or a copy of EditorInfo (it may contain surrounding text).
internal class TextObservation(
    val snapshotId: String,
    val owner: String,
    val windowId: Int,
    val uiHash: Long,
    editor: Any?,
    private val observedAt: Long,
) {
    private val observed = WeakReference(editor)
    fun fresh(now: Long): Boolean = now - observedAt in 0L..60_000L
    fun sameEditor(current: Any?): Boolean = current != null && observed.get() === current
}

private val sensitive = Regex(
    "password|passwd|passcode|passphrase|pwd|otp|one[ _-]?time|verification|verify|security[ _-]?code|" +
        "auth[ _-]?code|captcha|2fa|cvv|cvc|\\bpin|密码|口令|验证码|校验码|动态码|安全码|短信码|登录码|确认码|驗證碼|密碼|認証コード|パスワード", // i18n-ignore: field markers
    RegexOption.IGNORE_CASE,
)
private val search = Regex("search|搜索|搜一搜|查找", RegexOption.IGNORE_CASE) // i18n-ignore: field markers
private val code = Regex("[\\p{Nd}\\s-]{4,}")

internal fun safeSearchEditor(type: Int, options: Int, label: String, text: String): Boolean =
    type and (InputType.TYPE_MASK_CLASS or InputType.TYPE_MASK_VARIATION) == InputType.TYPE_CLASS_TEXT &&
        options and EditorInfo.IME_MASK_ACTION == EditorInfo.IME_ACTION_SEARCH &&
        options and EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING == 0 &&
        search.containsMatchIn(label) && !sensitive.containsMatchIn(label) &&
        text.isNotBlank() && text.length <= 1024 && text.none { it.isISOControl() } && !code.matches(text)

internal fun safeTextTarget(type: Int, label: String): Boolean {
    if (sensitive.containsMatchIn(label)) return false
    val variation = type and InputType.TYPE_MASK_VARIATION
    return when (type and InputType.TYPE_MASK_CLASS) {
        InputType.TYPE_CLASS_TEXT -> variation != InputType.TYPE_TEXT_VARIATION_PASSWORD &&
            variation != InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD && variation != InputType.TYPE_TEXT_VARIATION_WEB_PASSWORD
        InputType.TYPE_CLASS_NUMBER -> variation != InputType.TYPE_NUMBER_VARIATION_PASSWORD
        else -> true
    }
}

internal fun List<AccessibilityWindowInfo>.ownerApplicationWindows(owner: String): List<AccessibilityWindowInfo> =
    filter {
        it.id >= 0 && it.type == AccessibilityWindowInfo.TYPE_APPLICATION &&
            it.root?.packageName?.toString() == owner
    }

/**
 * Stable ownership anchor for the editor that receives text.
 *
 * Window `isFocused`/`isActive` are not reliable focus signals while an IME is open on some OEM
 * builds (observed on Xiaomi/HyperOS Android 16): the IME window can be the only window reporting
 * focused, or the owner application window can report `isFocused=false` even though its editor has
 * focus and the keyboard is up. Requiring the owner window to be focused/active therefore left the
 * text target unbuilt and every input failed before writing. Focus is re-validated at write time on
 * the live node and the IME InputConnection (with readback), so here we only pick a stable owner
 * application window: focused first, then active, then topmost by layer, then lowest id.
 */
internal fun List<AccessibilityWindowInfo>.textWindow(owner: String): Int? =
    ownerApplicationWindows(owner)
        .sortedWith(
            compareByDescending<AccessibilityWindowInfo> { it.isFocused }
                .thenByDescending { it.isActive }
                .thenByDescending { it.layer }
                .thenBy { it.id },
        )
        .firstOrNull()
        ?.id

/** True when [windowId] is one of this owner's application windows (focus may move between them). */
internal fun List<AccessibilityWindowInfo>.isOwnerApplicationWindow(owner: String, windowId: Int): Boolean =
    ownerApplicationWindows(owner).any { it.id == windowId }

/** Compact, text-free window topology for a hand-off reason when no target can be established. */
internal fun List<AccessibilityWindowInfo>.windowFocusSummary(owner: String? = null): String {
    val items = joinToString(separator = ",") { w ->
        val kind = when (w.type) {
            AccessibilityWindowInfo.TYPE_APPLICATION -> "app"
            AccessibilityWindowInfo.TYPE_INPUT_METHOD -> "ime"
            AccessibilityWindowInfo.TYPE_SYSTEM -> "sys"
            AccessibilityWindowInfo.TYPE_ACCESSIBILITY_OVERLAY -> "ovl"
            else -> "t${w.type}"
        }
        val pkg = w.root?.packageName?.toString()?.let { it.takeLast(14) } ?: "-"
        buildString {
            append(w.id).append(':').append(kind)
            append(if (w.isFocused) "F" else "-")
            append(if (w.isActive) "A" else "-")
            append(':').append(pkg)
        }
    }
    val base = "wins[$items]"
    val withOwner = if (owner != null) "$base owner=${owner.takeLast(18)}" else base
    return withOwner.take(200)
}

internal suspend fun PhoneControlAccessibilityService.activeEditor(): EditorInfo? {
    if (Build.VERSION.SDK_INT < 33 || !PhoneControlGateState.isMasterEnabled()) return null
    return withContext(Dispatchers.Main.immediate) {
        runCatching { inputMethod?.takeIf { it.currentInputStarted }?.currentInputEditorInfo }.getOrNull()
    }
}

internal fun AccessibilityNodeInfo.acceptsDirectText(): Boolean =
    isEditable || actionList.any { it.id == AccessibilityNodeInfo.ACTION_SET_TEXT }

internal fun AccessibilityNodeInfo.isSensitiveField(): Boolean =
    isPassword || (Build.VERSION.SDK_INT >= 34 && isAccessibilityDataSensitive)

internal fun AccessibilityNodeInfo.targetLabel(): String =
    listOfNotNull(hintText, contentDescription, viewIdResourceName, text).joinToString(" ")

internal fun CollectedScreen.safeForSearch(): Boolean =
    imeVisible && !hasPasswordField && nodes.none {
        it.element.editable || it.element.secret || it.node.isSensitiveField() ||
            !safeTextTarget(it.node.inputType, it.node.targetLabel())
    } && visibleTexts.none(sensitive::containsMatchIn)

// Use the observed editor's identity, not connection wrapper identity (Android may allocate
// a wrapper per getter). Read at most one character on either side before submitting. Never
// emulate clear_first with selection/deletion: only an empty field supports either mode here.
@TargetApi(33)
internal suspend fun PhoneControlAccessibilityService.commitSearch(
    target: TextObservation,
    text: String,
    authorize: (ActionRiskContext) -> Boolean,
    freshScreen: () -> CollectedScreen?,
): Boolean {
    val editor = activeEditor() ?: return false
    if (!target.sameEditor(editor) || editor.packageName != target.owner) return false
    fun currentLabel() = listOfNotNull(editor.hintText, editor.label, editor.fieldName).joinToString(" ")
    val label = currentLabel()
    if (editor.privateImeOptions != null || editor.actionLabel != null) return false
    if (!safeSearchEditor(editor.inputType, editor.imeOptions, label, text)) return false
    val screen = freshScreen()?.takeIf { it.safeForSearch() } ?: return false
    val risk = ActionRiskContext("input_text", label, editor.fieldName.orEmpty(), target.owner, screen.visibleTexts)
    if (!authorize(risk)) return false
    val connection = withContext(Dispatchers.Main.immediate) {
        inputMethod?.takeIf { it.currentInputStarted && it.currentInputEditorInfo === editor }?.currentInputConnection
    } ?: return false
    return commitOnce(
        text,
        matches = { expected ->
            if (!target.sameEditor(activeEditor()) || !authorize(risk)) return@commitOnce false
            val around = connection.getSurroundingText(expected.length + 1, 1, 0) ?: return@commitOnce false
            // The same connection may answer after focus moved. A delayed echo is not confirmation.
            around.offset == 0 && around.selectionStart == expected.length && around.selectionEnd == expected.length &&
                expected.contentEquals(around.text) && target.sameEditor(activeEditor()) &&
                windowsOnDisplay(Display.DEFAULT_DISPLAY).textWindow(target.owner) == target.windowId && authorize(risk)
        },
        dispatch = { value ->
            // The binder read can block while the user switches screens.
            if (freshScreen()?.safeForSearch() != true) return@commitOnce false
            withContext(Dispatchers.Main.immediate) {
                val ime = inputMethod ?: return@withContext false
                if (!authorize(risk) || !PhoneControlGateState.isMasterEnabled() ||
                    PhoneControlAccessibilityService.instance.value !== this@commitSearch ||
                    !ime.currentInputStarted || ime.currentInputEditorInfo !== editor ||
                    editor.packageName != target.owner || editor.privateImeOptions != null || editor.actionLabel != null ||
                    currentLabel() != label || !safeSearchEditor(editor.inputType, editor.imeOptions, label, value)
                ) return@withContext false
                currentCoroutineContext().ensureActive()
                connection.commitText(value, 1, null)
                true
            }
        },
    )
}

/**
 * Generic whole-text entry through the currently focused editor's InputConnection, used as the
 * fallback when a named node rejects ACTION_SET_TEXT (some custom search views expose a node but do
 * not implement setText; their IME connection still accepts commitText, including CJK). The caller
 * has already re-validated the named node is focused and belongs to [owner] in [windowId], so this
 * resolves the live editor instead of requiring the observation-time editor identity. It commits
 * once and reads text and cursor back on the same connection; an unverified write is never success.
 */
@TargetApi(33)
internal suspend fun PhoneControlAccessibilityService.commitFocusedText(
    owner: String,
    windowId: Int,
    displayId: Int,
    text: String,
    authorize: (ActionRiskContext) -> Boolean,
    freshScreen: () -> CollectedScreen?,
): Boolean {
    val editor = activeEditor() ?: return false
    if (editor.packageName != owner) return false
    if (editor.privateImeOptions != null || editor.actionLabel != null) return false
    val label = listOfNotNull(editor.hintText, editor.label, editor.fieldName).joinToString(" ")
    if (!safeTextTarget(editor.inputType, label) || sensitive.containsMatchIn(label)) return false
    val screen = freshScreen()?.takeIf { !it.hasPasswordField } ?: return false
    val risk = ActionRiskContext("input_text", label, editor.fieldName.orEmpty(), owner, screen.visibleTexts)
    if (!authorize(risk)) return false
    fun editorStillCurrent(active: EditorInfo?): Boolean =
        active != null && active === editor && active.packageName == owner &&
            active.privateImeOptions == null && active.actionLabel == null &&
            safeTextTarget(active.inputType, label)
    val connection = withContext(Dispatchers.Main.immediate) {
        inputMethod?.takeIf { it.currentInputStarted && it.currentInputEditorInfo === editor }?.currentInputConnection
    } ?: return false

    suspend fun readbackMatches(expected: String): Boolean {
        if (!editorStillCurrent(activeEditor()) || !authorize(risk)) return false
        val around = connection.getSurroundingText(expected.length + 1, 1, 0) ?: return false
        // Replacing the whole field leaves the cursor at the end and no surrounding text.
        val exact = around.selectionStart == expected.length && around.selectionEnd == expected.length &&
            expected.contentEquals(around.text)
        return exact && windowsOnDisplay(displayId).isOwnerApplicationWindow(owner, windowId) && authorize(risk)
    }

    // Already showing the requested value (e.g. a previous attempt landed): verify, do not write again.
    if (readbackMatches(text)) return true

    // Replace the whole field even when it carries prefilled text: select all, then commit once so the
    // selection is replaced rather than appended. Verify on the same connection; never retry a mismatch.
    val dispatched = withContext(Dispatchers.Main.immediate) {
        val ime = inputMethod ?: return@withContext false
        val current = ime.currentInputEditorInfo
        if (!authorize(risk) || !PhoneControlGateState.isMasterEnabled() ||
            PhoneControlAccessibilityService.instance.value !== this@commitFocusedText ||
            !ime.currentInputStarted || !editorStillCurrent(current) ||
            !windowsOnDisplay(displayId).isOwnerApplicationWindow(owner, windowId) ||
            freshScreen()?.hasPasswordField == true
        ) return@withContext false
        currentCoroutineContext().ensureActive()
        val existing = runCatching {
            connection.getSurroundingText(4096, 4096, 0)?.text?.toString().orEmpty()
        }.getOrDefault("")
        // Select the existing value so commitText replaces it rather than appending. The return value
        // is not trusted (stub/device variance); the readback below proves the final field contents.
        if (existing.isNotEmpty()) {
            runCatching { connection.setSelection(0, existing.length) }
                .onFailure { /* selection is best-effort; readback verifies the result */ }
        }
        connection.commitText(text, 1, null)
        true
    }
    return dispatched && readbackMatches(text)
}

// commitText returns void. Verify on the same connection, never retry on a mismatch.
internal suspend fun commitOnce(
    text: String,
    matches: suspend (String) -> Boolean,
    dispatch: suspend (String) -> Boolean,
): Boolean = matches("") && dispatch(text) && matches(text)
