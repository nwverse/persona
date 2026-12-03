package persona.spacepro.platform

import android.Manifest
import android.app.Activity
import android.app.AlertDialog
import android.content.Intent
import android.net.Uri
import android.webkit.MimeTypeMap
import android.webkit.PermissionRequest
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebView
import androidx.activity.result.ActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import persona.spacepro.R
import persona.spacepro.remote.HubScreenPage

/** Routes only this paired workspace's browser inputs to Android's consent and document pickers. */
internal open class WorkspaceWebMedia(private val view: WebView, private val isTrustedPage: (String) -> Boolean, origin: String) : WebChromeClient() {
    private val downloads = WorkspaceWebDownloads(view, origin, isTrustedPage)
    private class Pick(val page: String, val types: WorkspaceFileTypes, val multiple: Boolean, val callback: ValueCallback<Array<Uri>>) {
        var cancelSystem: (() -> Unit)? = null
    }

    private class Microphone(val page: String, val request: PermissionRequest) {
        var dialog: AlertDialog? = null
        var cancelSystem: (() -> Unit)? = null
    }

    private var files: Pick? = null
    private var mic: Microphone? = null

    fun invalidateDocument() {
        downloads.invalidate()
        files?.let { finishFiles(it, null) }
        mic?.let { finishMicrophone(it, false) }
    }

    fun onLocationChanged(url: String?) {
        downloads.invalidate(url)
        files?.takeIf { it.page != url }?.let { finishFiles(it, null) }
        mic?.takeIf { it.page != url }?.let { finishMicrophone(it, false) }
    }

    private fun page(): String? = view.url?.takeIf { view.webChromeClient === this && isTrustedPage(it) }

    final override fun onShowFileChooser(webView: WebView, filePathCallback: ValueCallback<Array<Uri>>, fileChooserParams: FileChooserParams): Boolean {
        val page = page()
        val types = WorkspaceFileTypes.from(fileChooserParams.acceptTypes) { MimeTypeMap.getSingleton().getMimeTypeFromExtension(it) }
        val multiple = fileChooserParams.mode == FileChooserParams.MODE_OPEN_MULTIPLE
        if (webView !== view || page == null || types == null || files != null || (!multiple && fileChooserParams.mode != FileChooserParams.MODE_OPEN)) {
            filePathCallback.onReceiveValue(null)
            return true
        }
        val pick = Pick(page, types, multiple, filePathCallback)
        files = pick
        checkInput(pick, finish = false) { host ->
            val mime = pick.types.mimeTypes.toTypedArray()
            val intent = if (pick.multiple) ActivityResultContracts.OpenMultipleDocuments().createIntent(host, mime)
                else ActivityResultContracts.OpenDocument().createIntent(host, mime)
            intent.addCategory(Intent.CATEGORY_OPENABLE)
            pick.cancelSystem = host.launchForWorkspace(ActivityResultContracts.StartActivityForResult(), intent) { result ->
                val uris = readableUris(host, result, pick.multiple)
                if (uris == null) finishFiles(pick, null)
                else checkInput(pick, finish = true) { finishFiles(pick, uris) }
            }
        }
        return true
    }

    private fun checkInput(pick: Pick, finish: Boolean, proceed: (LaunchActivity) -> Unit) {
        if (files !== pick) return
        if (page() != pick.page) return finishFiles(pick, null)
        // The main document proves the exact input that opened this chooser, including after a SPA route change.
        val script = "window.__personaSpaceProFileInput?.('${pick.types.inputId}', $finish) === true"
        view.evaluateJavascript(script) { value ->
            if (files !== pick) return@evaluateJavascript
            val host = LaunchActivity.workspaceHost()
            if (value == "true" && host != null && page() == pick.page) proceed(host) else finishFiles(pick, null)
        }
    }

    private fun readableUris(host: LaunchActivity, result: ActivityResult?, multiple: Boolean): Array<Uri>? {
        val data = result?.data ?: return null
        if (result.resultCode != Activity.RESULT_OK || data.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION == 0) return null
        val selected = ActivityResultContracts.OpenMultipleDocuments().parseResult(result.resultCode, data)
        if (selected.isEmpty() || (!multiple && selected.size != 1)) return null
        return try {
            val safe = selected.all { host.hasWorkspaceGrant(it, Intent.FLAG_GRANT_READ_URI_PERMISSION) }
            if (safe) selected.toTypedArray() else null
        } catch (_: SecurityException) {
            null
        }
    }

    private fun finishFiles(pick: Pick, result: Array<Uri>?) {
        if (files !== pick) return
        files = null
        pick.cancelSystem?.invoke()
        pick.callback.onReceiveValue(result)
    }

    final override fun onPermissionRequest(request: PermissionRequest) {
        val address = page()
        val origin = request.origin.toString()
        val host = LaunchActivity.workspaceHost()
        if (host == null || address == null || mic != null || !isTrustedPage(origin) || !HubScreenPage.isSameHubOrigin(origin, address) ||
            request.resources.singleOrNull() != PermissionRequest.RESOURCE_AUDIO_CAPTURE) {
            request.deny()
            return
        }
        val asking = Microphone(address, request)
        mic = asking
        try {
            asking.dialog = AlertDialog.Builder(host)
                .setTitle(R.string.spacepro_web_microphone_title)
                .setMessage(R.string.spacepro_web_microphone_message)
                .setNegativeButton(android.R.string.cancel) { _, _ -> finishMicrophone(asking, false) }
                .setPositiveButton(R.string.spacepro_quick_chip_allow_once) { _, _ ->
                    if (page() != asking.page) finishMicrophone(asking, false)
                    else asking.cancelSystem = host.launchForWorkspace(ActivityResultContracts.RequestPermission(), Manifest.permission.RECORD_AUDIO) {
                        finishMicrophone(asking, it == true)
                    }
                }
                .setOnCancelListener { finishMicrophone(asking, false) }
                .show()
        } catch (_: android.view.WindowManager.BadTokenException) {
            finishMicrophone(asking, false)
        }
    }

    final override fun onPermissionRequestCanceled(request: PermissionRequest) {
        mic?.takeIf { it.request === request }?.let { finishMicrophone(it, null) }
    }

    private fun finishMicrophone(asking: Microphone, granted: Boolean?) {
        if (mic !== asking) return
        mic = null
        asking.cancelSystem?.invoke()
        asking.dialog?.dismiss()
        if (granted == null) return // Chromium closed its own request while the person was deciding.
        if (granted && page() == asking.page) asking.request.grant(arrayOf(PermissionRequest.RESOURCE_AUDIO_CAPTURE))
        else asking.request.deny()
    }
}
