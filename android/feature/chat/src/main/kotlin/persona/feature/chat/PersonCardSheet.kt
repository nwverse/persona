package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import persona.core.contracts.api.MessagingSourceID
import persona.core.contracts.api.PeopleLookupAction
import persona.core.contracts.api.PeopleLookupActionKind
import persona.core.contracts.api.PeopleLookupCard
import persona.core.contracts.api.PeopleLookupField
import persona.core.contracts.api.PeopleLookupStore
import persona.core.contracts.api.PeopleLookupUserID
import persona.core.contracts.api.ResolvedPerson
import persona.core.designsystem.ContentTokens
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JChip
import persona.core.designsystem.JDivider
import persona.core.designsystem.JSheet
import persona.core.designsystem.JSpinner
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rememberCopy
import androidx.compose.ui.semantics.Role
import java.net.URI
import java.util.Locale

internal const val PERSON_CARD_SHEET_TAG = "person_card_sheet"

/** Resolved view model for [PersonCardSheet], merging immediate resolve summary with on-demand `/card` details. */
internal data class PersonCardModel(
    val displayName: String,
    val handle: String?,
    val secondaryId: String?,
    val subtitle: String?,
    val avatarUrl: String?,
    val sourceLabel: String?,
    val fields: List<PeopleLookupField>,
    val chatAction: PeopleLookupAction?,
    val externalUrl: String?,
    val externalLabel: String?,
    val copyTarget: String,
    val copyLabel: String?,
)

/** Validates that [raw] is a safe `https://` URL without embedded credentials (matching server & Web rules). */
internal fun safeHttpsUrl(raw: String?): String? {
    val trimmed = raw?.trim()?.takeIf { it.isNotEmpty() && it.length <= 2048 } ?: return null
    val uri = runCatching { URI(trimmed) }.getOrNull() ?: return null
    if (!uri.scheme.equals("https", ignoreCase = true)) return null
    if (uri.host.isNullOrBlank() || uri.rawUserInfo != null) return null
    return uri.toASCIIString()
}

/** Messaging sources that Android's native conversation routes currently support (`LarkChatRoute` / `LarkMessagesRoute`). */
fun supportsNativeMessagingSource(source: MessagingSourceID): Boolean =
    source.raw.trim().equals("lark", ignoreCase = true)

internal fun mergePersonCardModel(
    person: ResolvedPerson,
    card: PeopleLookupCard?,
    canOpenMessagingSource: (MessagingSourceID) -> Boolean = { true },
): PersonCardModel {
    val activeCard = card?.takeIf { it.found }
    val displayName = activeCard?.name?.takeIf { it.isNotBlank() } ?: person.name
    val handle = activeCard?.handle?.takeIf { it.isNotBlank() } ?: person.handle?.takeIf { it.isNotBlank() }
    val personIdRaw = person.id.raw
    val secondaryId = when {
        handle != null && handle != displayName -> handle
        handle == null && personIdRaw.isNotBlank() && personIdRaw != displayName -> personIdRaw
        else -> null
    }
    val subtitle = activeCard?.subtitle?.takeIf { it.isNotBlank() } ?: person.subtitle?.takeIf { it.isNotBlank() }
    val avatarUrl = activeCard?.avatarUrl?.takeIf { it.isNotBlank() } ?: person.avatarUrl?.takeIf { it.isNotBlank() }
    val sourceLabel = activeCard?.sourceLabel?.takeIf { it.isNotBlank() } ?: person.sourceLabel.takeIf { it.isNotBlank() }
    val profileUrl = safeHttpsUrl(activeCard?.url) ?: safeHttpsUrl(person.url)
    val fields = activeCard?.cardFields?.takeIf { it.isNotEmpty() } ?: person.cardFields
    val rawActions = activeCard?.actions?.takeIf { it.isNotEmpty() } ?: person.actions

    var chatAction: PeopleLookupAction? = null
    var externalAction: PeopleLookupAction? = null
    var copyAction: PeopleLookupAction? = null
    for (action in rawActions) {
        when (action.kind) {
            PeopleLookupActionKind.OpenChat -> {
                val src = action.messagingSource
                val uid = action.userId
                if (chatAction == null && src != null && src.raw.isNotBlank() && uid != null && uid.raw.isNotBlank() && canOpenMessagingSource(src)) {
                    chatAction = action
                }
            }
            PeopleLookupActionKind.OpenUrl -> {
                if (externalAction == null && safeHttpsUrl(action.url) != null) {
                    externalAction = action
                }
            }
            PeopleLookupActionKind.CopyId -> {
                if (copyAction == null && !action.value.isNullOrBlank()) {
                    copyAction = action
                }
            }
            is PeopleLookupActionKind.Unknown -> Unit
        }
    }
    val externalUrl = safeHttpsUrl(externalAction?.url) ?: profileUrl
    val externalLabel = externalAction?.label?.takeIf { it.isNotBlank() }
    val copyTarget = copyAction?.value?.takeIf { it.isNotBlank() } ?: handle ?: personIdRaw
    val copyLabel = copyAction?.label?.takeIf { it.isNotBlank() }

    return PersonCardModel(
        displayName = displayName,
        handle = handle,
        secondaryId = secondaryId,
        subtitle = subtitle,
        avatarUrl = avatarUrl,
        sourceLabel = sourceLabel,
        fields = fields,
        chatAction = chatAction,
        externalUrl = externalUrl,
        externalLabel = externalLabel,
        copyTarget = copyTarget,
        copyLabel = copyLabel,
    )
}

/**
 * Native Compose bottom sheet for an inline person pill (`people_lookup`):
 * shows the resolved summary immediately, asynchronously fetches localized full details from
 * `POST /api/v1/people-lookup/card` when [ResolvedPerson.hasCard] is true, and exposes
 * `open_chat` (only for messaging sources Android can navigate to), `open_url` (`https://` only),
 * and `copy_id` actions.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun PersonCardSheet(
    person: ResolvedPerson,
    store: PeopleLookupStore?,
    onDismiss: () -> Unit,
    canOpenMessagingSource: (MessagingSourceID) -> Boolean = ::supportsNativeMessagingSource,
    onOpenChatConversation: ((messagingSource: MessagingSourceID, conversationId: String) -> Unit)? = null,
    onOpenExternalUrl: ((String) -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val copy = rememberCopy()
    val feedback = LocalAppFeedback.current
    val resources = LocalResources.current
    val uriHandler = LocalUriHandler.current
    val scope = rememberCoroutineScope()

    var card by remember(person.extension, person.contribution, person.id) {
        mutableStateOf<PeopleLookupCard?>(null)
    }
    var loading by remember(person.extension, person.contribution, person.id, person.hasCard) {
        mutableStateOf(person.hasCard && store != null)
    }
    var busyChat by remember(person.extension, person.contribution, person.id) {
        mutableStateOf(false)
    }

    LaunchedEffect(person.extension, person.contribution, person.id, person.hasCard, store) {
        if (!person.hasCard || store == null) {
            loading = false
            return@LaunchedEffect
        }
        loading = true
        try {
            val fetched = store.fetchCard(person)
            if (fetched.found) card = fetched
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            // Keep resolve summary visible when on-demand card fetch fails.
        } finally {
            loading = false
        }
    }

    val model = remember(person, card, canOpenMessagingSource) {
        mergePersonCardModel(person, card, canOpenMessagingSource)
    }
    val fallbackCopyLabel = stringResource(
        if (model.handle != null) R.string.chat_people_lookup_copy_handle else R.string.chat_people_lookup_copy_id,
    )
    val fallbackExternalLabel = stringResource(R.string.chat_people_lookup_open_profile)

    JSheet(
        onDismiss = onDismiss,
        modifier = Modifier.testTag(PERSON_CARD_SHEET_TAG),
        scrollable = true,
        skipPartiallyExpanded = true,
    ) {
        PersonCardBody(
            model = model,
            store = store,
            loading = loading,
            busyChat = busyChat,
            fallbackCopyLabel = fallbackCopyLabel,
            fallbackExternalLabel = fallbackExternalLabel,
            onCopyText = {
                copy(
                    model.copyTarget,
                    resources.getString(R.string.chat_people_lookup_copied),
                )
            },
            onOpenProfileLink = { safeUrl ->
                onDismiss()
                if (onOpenExternalUrl != null) {
                    onOpenExternalUrl(safeUrl)
                } else {
                    val _ = runCatching { uriHandler.openUri(safeUrl) }
                }
            },
            onSendMessage = if (model.chatAction != null && store != null && onOpenChatConversation != null) {
                { source, userId ->
                    if (!busyChat) {
                        busyChat = true
                        scope.launch {
                            try {
                                val opened = store.openChat(source, userId)
                                val convId = opened.conversationId.trim()
                                onDismiss()
                                onOpenChatConversation(source, convId)
                            } catch (cancelled: CancellationException) {
                                throw cancelled
                            } catch (_: Exception) {
                                feedback?.notice(
                                    resources.getString(R.string.chat_people_lookup_open_chat_failed),
                                    FeedbackStyle.Error,
                                )
                            } finally {
                                busyChat = false
                            }
                        }
                    }
                }
            } else null,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun PersonCardBody(
    model: PersonCardModel,
    store: PeopleLookupStore?,
    loading: Boolean,
    busyChat: Boolean,
    fallbackCopyLabel: String,
    fallbackExternalLabel: String,
    onCopyText: () -> Unit,
    onOpenProfileLink: (String) -> Unit,
    onSendMessage: ((source: MessagingSourceID, userId: PeopleLookupUserID) -> Unit)?,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        // Header: avatar + display name + source badge + secondary handle/id + subtitle.
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.Top,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m),
        ) {
            PersonLookupAvatar(
                name = model.displayName,
                avatarUrl = model.avatarUrl,
                store = store,
                size = ContentTokens.mediumAvatar,
            )
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    Text(
                        text = model.displayName,
                        style = type.headline,
                        color = palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                    model.sourceLabel?.let { label ->
                        Box(
                            modifier = Modifier
                                .clip(RoundedCornerShape(Tokens.Radius.badge))
                                .background(palette.inlineCodeFill)
                                .padding(horizontal = Tokens.Space.sm, vertical = Tokens.Space.xxs),
                        ) {
                            Text(
                                text = label,
                                style = type.label.copy(fontWeight = FontWeight.Medium),
                                color = palette.ink3,
                                maxLines = 1,
                                softWrap = false,
                            )
                        }
                    }
                }
                model.secondaryId?.let { secondary ->
                    Text(
                        text = secondary,
                        style = type.caption,
                        color = palette.ink3,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                model.subtitle?.let { sub ->
                    Text(
                        text = sub,
                        style = type.callout,
                        color = palette.ink2,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }

        // Loading indicator while fetching full card fields.
        if (loading && model.fields.isEmpty()) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JSpinner(Modifier.size(Tokens.Size.markS), color = palette.ink3)
                Text(
                    text = stringResource(R.string.chat_people_lookup_loading),
                    style = type.caption,
                    color = palette.ink3,
                )
            }
        }

        // Localized profile fields (department, email, status, etc.).
        if (model.fields.isNotEmpty()) {
            JDivider()
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                model.fields.forEach { field ->
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.Top,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m),
                    ) {
                        Text(
                            text = field.label,
                            style = type.caption,
                            color = palette.ink3,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.width(ContentTokens.profileLabelWidth),
                        )
                        Text(
                            text = field.value,
                            style = type.callout,
                            color = palette.ink2,
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
            }
        }

        // Action row: open_chat (primary), open_url (secondary), copy_id (secondary).
        JDivider()
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            val chatAction = model.chatAction
            val source = chatAction?.messagingSource
            val userId = chatAction?.userId
            if (chatAction != null && source != null && userId != null && onSendMessage != null) {
                val sendMessage = { onSendMessage(source, userId) }
                JButton(
                    text = chatAction.label,
                    onClick = sendMessage,
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Small,
                    icon = PersonaIcons.conversation,
                    loading = busyChat,
                )
            }

            model.externalUrl?.let { safeUrl ->
                JChip(
                    text = model.externalLabel ?: fallbackExternalLabel,
                    onClick = { onOpenProfileLink(safeUrl) },
                    icon = PersonaIcons.openExternal,
                    role = Role.Button,
                )
            }

            if (model.copyTarget.isNotBlank()) {
                JButton(
                    text = model.copyLabel ?: fallbackCopyLabel,
                    onClick = onCopyText,
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    icon = PersonaIcons.copy,
                )
            }
        }
        Spacer(Modifier.height(Tokens.Space.xs))
    }
}
