package persona.feature.chat

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.ui.Alignment
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import persona.core.contracts.Session
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.OutboxCommand
import persona.core.contracts.api.OutboxView

// The lab composer has no normal-send callback, uploads, draft sync or automatic replay.
@Composable
internal fun PrivateOutbox(session: Session, actions: ChatActions, shared: MutableState<OutboxView?>? = null, useBody: Boolean = false): Boolean =
    key(session.machineId, session.sessionId) {
        BoundOutbox(session, actions, shared, useBody)
    }

@Composable
private fun BoundOutbox(session: Session, actions: ChatActions, shared: MutableState<OutboxView?>?, useBody: Boolean): Boolean {
    val scope = rememberCoroutineScope()
    var view by remember { mutableStateOf<OutboxView?>(null) }
    var busy by remember { mutableStateOf(false) }
    var failed by remember { mutableStateOf(false) }
    var draft by remember { mutableStateOf("") }
    var pendingId by remember { mutableStateOf<String?>(null) }
    var confirm by remember { mutableStateOf<String?>(null) }
    fun submit(action: String, id: String? = null) {
        if (busy || (failed && action != "status")) return
        val cmd = OutboxCommand(action, view?.revision?.takeUnless { action == "status" }, id, draft.takeIf { action == "hold" })
        if (action == "hold") pendingId = id
        busy = true
        scope.launch {
            try {
                val next = actions.privateOutbox(session, cmd)
                if (next.rows.any { it.id == pendingId }) {
                    draft = ""
                    pendingId = null
                }
                view = next
                shared?.value = next
                failed = false
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                failed = true
            } finally {
                busy = false
            }
        }
    }
    LaunchedEffect(Unit) { submit("status") }
    val current = view
    if (current?.bound == false && draft.isEmpty() && !failed) return false
    val ready = !busy && !failed
    val pending = current?.pending.orEmpty()
    // Bounded status reads only. Never repeat an action after a lost response.
    val watching = current?.rows?.lastOrNull {
        it.state == "queued" || it.state == "unknown" || (it.state == "consumed" && it.reply == null)
    }
    LaunchedEffect(current?.enabled, watching?.id, failed) {
        if (current?.enabled == true && watching != null && !failed) {
            repeat(36) {
                kotlinx.coroutines.delay(5000)
                if (!busy && confirm == null) submit("status")
            }
        }
    }
    Column(Modifier.fillMaxWidth().heightIn(max = 310.dp).verticalScroll(rememberScrollState()).padding(horizontal = 12.dp)) {
        Row {
            TextButton(enabled = !busy, onClick = { submit("status") }) {
                Text(stringResource(if (busy) R.string.focus_busy else R.string.focus_refresh))
            }
            if (current != null) {
                TextButton(enabled = ready && pending.isEmpty() && draft.isEmpty(),
                    onClick = { submit(if (current.enabled) "disable" else "enable") }) {
                    Text(stringResource(if (current.enabled) R.string.focus_disable else R.string.focus_enable))
                }
            }
        }
        if (failed) Text(stringResource(R.string.focus_failure), color = MaterialTheme.colorScheme.error)
        if (current?.enabled == false && draft.isNotEmpty()) {
            TextButton(enabled = ready, onClick = { draft = ""; pendingId = null }) {
                Text(stringResource(R.string.focus_discard))
            }
        }
        if (current?.enabled == true) {
            Text(stringResource(R.string.focus_tip))
            if (current.full) Text(stringResource(R.string.focus_full), color = MaterialTheme.colorScheme.error)
            if (current.archived > 0) Text(stringResource(R.string.focus_archived, current.archived))
            for (row in pending + current.rows.filter { it.state == "cancelled" || it.state == "consumed" }.takeLast(3).asReversed()) {
                val label = when (row.state) {
                    "held" -> R.string.focus_held
                    "queued" -> R.string.focus_queued
                    "consumed" -> if (row.reply.isNullOrBlank()) R.string.focus_consumed else R.string.focus_replied
                    "cancelled" -> R.string.focus_cancelled
                    else -> R.string.focus_unknown
                }
                Text("#" + (current.archived + current.rows.indexOf(row) + 1) + " · " + row.id.takeLast(8) + " · " + stringResource(label))
                if (row.state == "consumed" && (!useBody || row.body == null)) {
                    row.reply?.takeIf { it.isNotBlank() }?.let { reply ->
                        androidx.compose.foundation.text.selection.SelectionContainer {
                            Text(reply, color = MaterialTheme.colorScheme.primary)
                        }
                    }
                }
                Row {
                    if (row.state == "held") {
                        TextButton(enabled = ready && row == pending.firstOrNull(), onClick = { confirm = row.id }) {
                            Text(stringResource(R.string.focus_continue))
                        }
                        TextButton(enabled = ready, onClick = { submit("cancel", row.id) }) {
                            Text(stringResource(R.string.focus_cancel))
                        }
                    } else if (row.state == "queued" || row.state == "unknown") {
                        TextButton(enabled = ready, onClick = { submit("check", row.id) }) {
                            Text(stringResource(R.string.focus_check))
                        }
                    }
                }
            }
            // After status recovery the draft is editable. Keep its ID until acknowledged.
            OutlinedTextField(draft, { draft = it }, enabled = ready, maxLines = 4,
                label = { Text(stringResource(R.string.focus_draft)) })
            Button(enabled = ready && !current.full && draft.isNotBlank(), onClick = { submit("hold", pendingId ?: UUID.randomUUID().toString()) }) {
                Text(stringResource(R.string.focus_save))
            }
        }
    }
    confirm?.let { id ->
        AlertDialog(onDismissRequest = { confirm = null },
            text = { Text(stringResource(R.string.focus_confirm, id.takeLast(8))) },
            confirmButton = { TextButton(onClick = { confirm = null; submit("release-once", id) }) {
                Text(stringResource(R.string.focus_continue))
            } },
            dismissButton = { TextButton(onClick = { confirm = null }) { Text(stringResource(android.R.string.cancel)) } })
    }
    return current?.enabled != false || failed || busy || draft.isNotEmpty()
}

// Render only authenticated, consumed pairs when the normal reader has no history.
@Composable
internal fun PrivateTranscript(view: OutboxView, modifier: Modifier = Modifier) {
    if (!view.enabled || !view.bound) return
    val turns = view.rows.filter { it.state == "consumed" && !it.body.isNullOrBlank() }
    LazyColumn(modifier, reverseLayout = true, contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(16.dp)) {
        items(turns.asReversed(), key = { it.id }) { row ->
            Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Surface(Modifier.align(Alignment.End).widthIn(max = 320.dp),
                    shape = MaterialTheme.shapes.large, color = MaterialTheme.colorScheme.secondaryContainer) {
                    androidx.compose.foundation.text.selection.SelectionContainer {
                        Text(row.body.orEmpty(), Modifier.padding(12.dp))
                    }
                }
                row.reply?.takeIf { it.isNotBlank() }?.let { text ->
                    androidx.compose.foundation.text.selection.SelectionContainer {
                        Text(text, Modifier.padding(horizontal = 4.dp))
                    }
                }
            }
        }
    }
}
