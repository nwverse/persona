package persona.feature.chat

import androidx.compose.foundation.text.InlineTextContent
import androidx.compose.foundation.text.appendInlineContent
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.isSpecified
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalWindowInfo
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.LinkAnnotation
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.text.TextLinkStyles
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.withLink
import com.mikepenz.markdown.annotator.DefaultAnnotatorSettings
import com.mikepenz.markdown.annotator.buildMarkdownAnnotatedString
import com.mikepenz.markdown.compose.extendedspans.ExtendedSpanPainter
import com.mikepenz.markdown.compose.extendedspans.ExtendedSpans
import com.mikepenz.markdown.compose.extendedspans.SpanDrawInstructions
import com.mikepenz.markdown.model.MarkdownAnnotator
import com.mikepenz.markdown.model.MarkdownExtendedSpans
import com.mikepenz.markdown.model.MarkdownInlineContent
import com.mikepenz.markdown.model.markdownAnnotator
import com.mikepenz.markdown.model.markdownExtendedSpans
import com.mikepenz.markdown.model.markdownInlineContent
import com.mikepenz.markdown.utils.getUnescapedTextInNode
import org.intellij.markdown.MarkdownElementTypes
import org.intellij.markdown.MarkdownTokenTypes
import org.intellij.markdown.ast.ASTNode
import org.intellij.markdown.ast.findChildOfType
import org.intellij.markdown.ast.getTextInNode
import org.intellij.markdown.flavours.gfm.GFMTokenTypes
import persona.core.contracts.api.PeopleLookupPrefix
import persona.core.contracts.api.PeopleLookupStore
import persona.core.contracts.api.ResolvedPerson
import persona.core.designsystem.PersonaFonts
import persona.core.designsystem.PersonaPalette
import persona.core.designsystem.PersonaType
import persona.core.designsystem.RichTextTokens
import persona.core.designsystem.Tokens
import persona.core.designsystem.buildExternalLinkTailContent
import persona.core.designsystem.buildInlineFileChipContent
import persona.core.designsystem.buildInlinePersonPillContent
import persona.core.domain.PersonRefs
import java.net.URI
import java.text.BreakIterator
import java.util.Locale

private const val INLINE_CODE_BG_TAG = "persona.inline_code_bg"
private const val SOFT_LINK_UNDERLINE_TAG = "persona.soft_link_underline"
private const val COMPOSE_INLINE_CONTENT_TAG = "androidx.compose.foundation.text.inlineContent"

internal enum class BlockTextRole { Body, H1, H2, H3, H4, H5, H6, Quote }

@Immutable
internal data class FileChipInlineSpec(
    val startOffset: Int,
    val endOffset: Int,
    val chipId: String,
    val uri: String,
    val path: String,
    val line: Int?,
    val rawLabel: String,
    val role: BlockTextRole,
)

@Immutable
internal data class ExternalLinkInlineSpec(
    val startOffset: Int,
    val endOffset: Int,
    val tailId: String,
    val url: String,
    val prefix: String,
    val lastCluster: String,
    val role: BlockTextRole,
)

@Immutable
internal data class PersonPillInlineSpec(
    val startOffset: Int,
    val endOffset: Int,
    val pillId: String,
    val query: String,
    val rawLabel: String,
    val person: ResolvedPerson,
    val role: BlockTextRole,
)

@Immutable
internal data class TextPersonRunSpec(
    val startOffset: Int,
    val endOffset: Int,
    val pills: List<PersonPillInlineSpec>,
)

@Immutable
internal data class RichTextInlineScan(
    val sourceLength: Int,
    val fileChips: Map<Int, FileChipInlineSpec>,
    val externalLinks: Map<Int, ExternalLinkInlineSpec>,
    val personPills: Map<Int, PersonPillInlineSpec> = emptyMap(),
    val textPersonRuns: Map<Int, TextPersonRunSpec> = emptyMap(),
) {
    val isEmpty: Boolean get() = fileChips.isEmpty() && externalLinks.isEmpty() && personPills.isEmpty() && textPersonRuns.isEmpty()

    fun allPersonPills(): Sequence<PersonPillInlineSpec> = sequence {
        yieldAll(personPills.values)
        for (run in textPersonRuns.values) yieldAll(run.pills)
    }
}

@Immutable
internal data class PreparedRichTextInlines(
    val inlineContent: MarkdownInlineContent,
    val extendedSpans: MarkdownExtendedSpans,
    val annotator: MarkdownAnnotator,
)

/** Whether [url] is an external `http(s)://` web link that should carry a trailing micro-arrow (`↗`). */
internal fun isExternalWebUrl(url: String): Boolean {
    val web = ChatLinks.webUrl(url) ?: return false
    if (ChatLinks.kind(web) != ChatLinkKind.Web) return false
    val host = runCatching { URI(web).host?.lowercase(Locale.ROOT) }.getOrNull() ?: return false
    return host != "localhost" && host != "127.0.0.1" && host != "::1" && host != "[::1]"
}

internal fun lastGraphemeStart(text: String): Int {
    if (text.length <= 1) return 0
    val iterator = BreakIterator.getCharacterInstance(Locale.ROOT)
    iterator.setText(text)
    val end = iterator.last()
    val prev = iterator.previous()
    return if (prev != BreakIterator.DONE && prev < end) prev else text.offsetByCodePoints(text.length, -1)
}

private val PLAIN_LINK_SETTINGS = DefaultAnnotatorSettings(
    linkTextSpanStyle = TextLinkStyles(),
    codeSpanStyle = SpanStyle(fontFamily = FontFamily.Monospace),
    annotator = markdownAnnotator { _, _ -> false },
    highlightSpanStyle = SpanStyle(),
)

private val DISALLOWED_EXTERNAL_ARROW_CHILDREN = setOf(
    MarkdownElementTypes.CODE_SPAN,
    MarkdownElementTypes.IMAGE,
    MarkdownElementTypes.EMPH,
    MarkdownElementTypes.STRONG,
    MarkdownElementTypes.INLINE_LINK,
    MarkdownElementTypes.AUTOLINK,
)

private fun ASTNode.containsComplexInline(): Boolean =
    type in DISALLOWED_EXTERNAL_ARROW_CHILDREN || children.any { it.containsComplexInline() }

private fun ASTNode.linkTextInner(): List<ASTNode> =
    if (children.size >= 2) children.subList(1, children.size - 1) else emptyList()

/** Whether [content] holds this node's whole range, so its text can be read from it. */
internal fun ASTNode.fitsIn(content: CharSequence): Boolean =
    startOffset in 0..endOffset && endOffset <= content.length

/**
 * Scans a parsed Markdown [root] for `persona-path:` file chips, external `http(s)://` links, and
 * matched `people_lookup` person capsules (inline code handles, explicit `persona://person/...` links,
 * and plain-text `@handle` mentions outside fenced/indented code blocks and ordinary links).
 */
internal fun scanRichTextInlines(
    root: ASTNode?,
    content: String,
    resolvePerson: ((String) -> ResolvedPerson?)? = null,
    allowedPersonPrefixes: Set<PeopleLookupPrefix> = emptySet(),
): RichTextInlineScan {
    if (root == null || content.isEmpty()) return RichTextInlineScan(content.length, emptyMap(), emptyMap())
    val chips = LinkedHashMap<Int, FileChipInlineSpec>()
    val external = LinkedHashMap<Int, ExternalLinkInlineSpec>()
    val personPills = LinkedHashMap<Int, PersonPillInlineSpec>()
    val textRuns = LinkedHashMap<Int, TextPersonRunSpec>()

    fun walk(node: ASTNode, role: BlockTextRole, insideLink: Boolean) {
        // A node whose range does not fit [content] was parsed from other text (an older streamed delta, or the
        // rewritten Markdown the parse ran on): reading it would throw, so it and its children stay plain text.
        if (!node.fitsIn(content)) return
        if (node.type == MarkdownElementTypes.CODE_FENCE || node.type == MarkdownElementTypes.CODE_BLOCK) return
        val nextRole = when (node.type) {
            MarkdownElementTypes.ATX_1, MarkdownElementTypes.SETEXT_1 -> BlockTextRole.H1
            MarkdownElementTypes.ATX_2, MarkdownElementTypes.SETEXT_2 -> BlockTextRole.H2
            MarkdownElementTypes.ATX_3 -> BlockTextRole.H3
            MarkdownElementTypes.ATX_4 -> BlockTextRole.H4
            MarkdownElementTypes.ATX_5 -> BlockTextRole.H5
            MarkdownElementTypes.ATX_6 -> BlockTextRole.H6
            MarkdownElementTypes.BLOCK_QUOTE -> BlockTextRole.Quote
            else -> role
        }
        when (node.type) {
            MarkdownElementTypes.INLINE_LINK -> {
                val destNode = node.findChildOfType(MarkdownElementTypes.LINK_DESTINATION)
                val dest = destNode?.getUnescapedTextInNode(content)?.trim()?.removeSurrounding("<", ">")?.trim()
                if (dest != null && resolvePerson != null) {
                    val personCand = PersonRefs.parsePersonaPersonHref(dest)
                    val matched = personCand?.let { resolvePerson(it.query) }
                    if (personCand != null && matched != null) {
                        val linkText = node.findChildOfType(MarkdownElementTypes.LINK_TEXT)
                        val inner = linkText?.linkTextInner()
                        val rawLabel = if (inner != null) {
                            buildAnnotatedString { buildMarkdownAnnotatedString(content, inner, PLAIN_LINK_SETTINGS) }.text
                        } else dest
                        personPills[node.startOffset] = PersonPillInlineSpec(
                            startOffset = node.startOffset,
                            endOffset = node.endOffset,
                            pillId = "persona-person-pill:${node.startOffset}",
                            query = personCand.query,
                            rawLabel = rawLabel.ifEmpty { matched.name },
                            person = matched,
                            role = nextRole,
                        )
                        return
                    }
                }
                if (dest != null && dest.startsWith(PathLinks.SCHEME)) {
                    val path = PathLinks.pathOf(dest)
                    if (path != null) {
                        val line = PathLinks.lineOf(dest)
                        val linkText = node.findChildOfType(MarkdownElementTypes.LINK_TEXT)
                        val inner = linkText?.linkTextInner()
                        val singleCode = inner?.singleOrNull()?.takeIf { it.type == MarkdownElementTypes.CODE_SPAN }
                        val rawLabel = when {
                            singleCode != null -> codeSpanWords(singleCode.getTextInNode(content).toString())
                            inner != null -> buildAnnotatedString {
                                buildMarkdownAnnotatedString(content, inner, PLAIN_LINK_SETTINGS)
                            }.text
                            else -> path
                        }.ifEmpty { path }
                        chips[node.startOffset] = FileChipInlineSpec(
                            startOffset = node.startOffset,
                            endOffset = node.endOffset,
                            chipId = "persona-file-chip:${node.startOffset}",
                            uri = dest,
                            path = path,
                            line = line,
                            rawLabel = rawLabel,
                            role = nextRole,
                        )
                        return
                    }
                } else if (dest != null && isExternalWebUrl(dest)) {
                    val linkText = node.findChildOfType(MarkdownElementTypes.LINK_TEXT)
                    val inner = linkText?.linkTextInner()
                    if (inner != null && inner.none { it.containsComplexInline() }) {
                        val built = buildAnnotatedString {
                            buildMarkdownAnnotatedString(content, inner, PLAIN_LINK_SETTINGS)
                        }
                        val label = built.text
                        if (label.isNotEmpty() && !label.last().isWhitespace() && built.spanStyles.isEmpty()) {
                            val split = lastGraphemeStart(label)
                            external[node.startOffset] = ExternalLinkInlineSpec(
                                startOffset = node.startOffset,
                                endOffset = node.endOffset,
                                tailId = "persona-ext-link:${node.startOffset}",
                                url = dest,
                                prefix = label.substring(0, split),
                                lastCluster = label.substring(split),
                                role = nextRole,
                            )
                            return
                        }
                    }
                }
                node.children.forEach { walk(it, nextRole, insideLink = true) }
                return
            }
            MarkdownElementTypes.FULL_REFERENCE_LINK,
            MarkdownElementTypes.SHORT_REFERENCE_LINK,
            MarkdownElementTypes.IMAGE,
            -> {
                node.children.forEach { walk(it, nextRole, insideLink = true) }
                return
            }
            MarkdownElementTypes.AUTOLINK -> {
                val raw = node.getUnescapedTextInNode(content).trim().removeSurrounding("<", ">").trim()
                if (raw.isNotEmpty() && resolvePerson != null) {
                    val personCand = PersonRefs.parsePersonaPersonHref(raw)
                    val matched = personCand?.let { resolvePerson(it.query) }
                    if (personCand != null && matched != null) {
                        personPills[node.startOffset] = PersonPillInlineSpec(
                            startOffset = node.startOffset,
                            endOffset = node.endOffset,
                            pillId = "persona-person-pill:${node.startOffset}",
                            query = personCand.query,
                            rawLabel = raw,
                            person = matched,
                            role = nextRole,
                        )
                        return
                    }
                }
                if (raw.isNotEmpty() && !raw.last().isWhitespace() && isExternalWebUrl(raw)) {
                    val split = lastGraphemeStart(raw)
                    external[node.startOffset] = ExternalLinkInlineSpec(
                        startOffset = node.startOffset,
                        endOffset = node.endOffset,
                        tailId = "persona-ext-link:${node.startOffset}",
                        url = raw,
                        prefix = raw.substring(0, split),
                        lastCluster = raw.substring(split),
                        role = nextRole,
                    )
                    return
                }
                return
            }
            GFMTokenTypes.GFM_AUTOLINK -> {
                val raw = node.getTextInNode(content).toString().trim()
                if (raw.isNotEmpty() && !raw.last().isWhitespace() && isExternalWebUrl(raw)) {
                    val split = lastGraphemeStart(raw)
                    external[node.startOffset] = ExternalLinkInlineSpec(
                        startOffset = node.startOffset,
                        endOffset = node.endOffset,
                        tailId = "persona-ext-link:${node.startOffset}",
                        url = raw,
                        prefix = raw.substring(0, split),
                        lastCluster = raw.substring(split),
                        role = nextRole,
                    )
                    return
                }
                return
            }
            MarkdownElementTypes.CODE_SPAN -> {
                if (!insideLink && resolvePerson != null) {
                    val words = codeSpanWords(node.getTextInNode(content).toString())
                    val cand = PersonRefs.codePersonCandidate(words, allowedPersonPrefixes)
                    val matched = cand?.let { resolvePerson(it.query) }
                    if (cand != null && matched != null) {
                        personPills[node.startOffset] = PersonPillInlineSpec(
                            startOffset = node.startOffset,
                            endOffset = node.endOffset,
                            pillId = "persona-person-pill:${node.startOffset}",
                            query = cand.query,
                            rawLabel = words,
                            person = matched,
                            role = nextRole,
                        )
                    }
                }
                return
            }
            MarkdownTokenTypes.TEXT -> {
                if (!insideLink && resolvePerson != null) {
                    val text = content.substring(node.startOffset, node.endOffset)
                    val refs = PersonRefs.findTextPersonRefs(text)
                    if (refs.isNotEmpty()) {
                        val matchedPills = refs.mapNotNull { ref ->
                            val person = resolvePerson(ref.query) ?: return@mapNotNull null
                            val absStart = node.startOffset + ref.start
                            val absEnd = node.startOffset + ref.end
                            PersonPillInlineSpec(
                                startOffset = absStart,
                                endOffset = absEnd,
                                pillId = "persona-person-pill:$absStart",
                                query = ref.query,
                                rawLabel = text.substring(ref.start, ref.end),
                                person = person,
                                role = nextRole,
                            )
                        }
                        if (matchedPills.isNotEmpty()) {
                            textRuns[node.startOffset] = TextPersonRunSpec(
                                startOffset = node.startOffset,
                                endOffset = node.endOffset,
                                pills = matchedPills,
                            )
                        }
                    }
                }
                return
            }
        }
        node.children.forEach { walk(it, nextRole, insideLink) }
    }

    walk(root, BlockTextRole.Body, insideLink = false)
    return RichTextInlineScan(content.length, chips, external, personPills, textRuns)
}

private fun BlockTextRole.styleOf(body: TextStyle, type: PersonaType, palette: PersonaPalette): TextStyle = when (this) {
    BlockTextRole.Body -> body
    BlockTextRole.H1 -> type.largeTitle
    BlockTextRole.H2 -> type.title
    BlockTextRole.H3 -> type.headline
    BlockTextRole.H4 -> type.bodyStrong
    BlockTextRole.H5 -> type.callout
    BlockTextRole.H6 -> type.caption
    BlockTextRole.Quote -> type.callout.copy(color = palette.ink2)
}

/** Builds a [MarkdownAnnotator] handling file chips, person pills, external-link micro-arrows, and borderless inline code. */
internal fun richTextAnnotator(
    scan: RichTextInlineScan,
    codeAnnotator: MarkdownAnnotator,
    linkStyles: TextLinkStyles,
    fileChipInk: Color,
    selecting: Boolean,
    onOpenPerson: ((ResolvedPerson) -> Unit)? = null,
): MarkdownAnnotator = markdownAnnotator { content, child ->
    if (content.length == scan.sourceLength) {
        val personPill = scan.personPills[child.startOffset]
        if (personPill != null && personPill.endOffset == child.endOffset) {
            if (personPill.startOffset > 0 && isCjkCodeNeighbor(content.codePointBefore(personPill.startOffset))) append('\u2009')
            if (!selecting && onOpenPerson != null) {
                withLink(LinkAnnotation.Clickable("person-pill:${personPill.query}") { onOpenPerson(personPill.person) }) {
                    appendInlineContent(personPill.pillId, alternateText = personPill.person.name)
                }
            } else {
                appendInlineContent(personPill.pillId, alternateText = personPill.person.name)
            }
            if (personPill.endOffset < content.length && isCjkCodeNeighbor(content.codePointAt(personPill.endOffset))) append('\u2009')
            return@markdownAnnotator true
        }
        val textRun = scan.textPersonRuns[child.startOffset]
        if (textRun != null && textRun.endOffset == child.endOffset) {
            var cursor = textRun.startOffset
            for (pill in textRun.pills) {
                if (pill.startOffset > cursor) {
                    append(content.substring(cursor, pill.startOffset))
                }
                if (pill.startOffset > 0 && isCjkCodeNeighbor(content.codePointBefore(pill.startOffset))) append('\u2009')
                if (!selecting && onOpenPerson != null) {
                    withLink(LinkAnnotation.Clickable("person-pill:${pill.query}") { onOpenPerson(pill.person) }) {
                        appendInlineContent(pill.pillId, alternateText = pill.person.name)
                    }
                } else {
                    appendInlineContent(pill.pillId, alternateText = pill.person.name)
                }
                if (pill.endOffset < content.length && isCjkCodeNeighbor(content.codePointAt(pill.endOffset))) append('\u2009')
                cursor = pill.endOffset
            }
            if (cursor < textRun.endOffset) {
                append(content.substring(cursor, textRun.endOffset))
            }
            return@markdownAnnotator true
        }
        val chip = scan.fileChips[child.startOffset]
        if (chip != null && chip.endOffset == child.endOffset) {
            if (chip.startOffset > 0 && isCjkCodeNeighbor(content.codePointBefore(chip.startOffset))) append('\u2009')
            if (!selecting) {
                withLink(LinkAnnotation.Url(chip.uri, TextLinkStyles(SpanStyle(color = fileChipInk)))) {
                    appendInlineContent(chip.chipId, alternateText = chip.rawLabel)
                }
            } else {
                appendInlineContent(chip.chipId, alternateText = chip.rawLabel)
            }
            if (chip.endOffset < content.length && isCjkCodeNeighbor(content.codePointAt(chip.endOffset))) append('\u2009')
            return@markdownAnnotator true
        }
        val ext = scan.externalLinks[child.startOffset]
        if (ext != null && ext.endOffset == child.endOffset) {
            withLink(LinkAnnotation.Url(ext.url, linkStyles)) {
                if (ext.prefix.isNotEmpty()) append(ext.prefix)
                appendInlineContent(ext.tailId, alternateText = ext.lastCluster)
            }
            return@markdownAnnotator true
        }
    }
    codeAnnotator.annotate?.invoke(this, content, child) == true
}

@Composable
internal fun rememberPreparedRichTextInlines(
    root: ASTNode?,
    source: String,
    bodyStyle: TextStyle,
    type: PersonaType,
    palette: PersonaPalette,
    codeInk: Color,
    selecting: Boolean,
    copy: ((String) -> Unit)?,
    streaming: Boolean = LocalReplyStreaming.current,
    peopleHost: PeopleLookupHost? = LocalPeopleLookupHost.current,
): PreparedRichTextInlines {
    val textMeasurer = rememberTextMeasurer()
    val density = LocalDensity.current
    val containerWidthPx = LocalWindowInfo.current.containerSize.width
    val maxChipWidthPx = remember(density, containerWidthPx) {
        val horizontalMarginPx = with(density) { (Tokens.Space.l * 2).roundToPx() }
        val floorPx = with(density) { RichTextTokens.fileChipMinWidth.roundToPx() }
        (containerWidthPx - horizontalMarginPx).coerceAtLeast(floorPx)
    }
    val store: PeopleLookupStore? = peopleHost?.store
    val peopleRevision = if (store != null) {
        store.revision.collectAsState().value
    } else 0L
    val allowedPrefixes = remember(store, peopleRevision) {
        store?.prefixes() ?: emptySet()
    }
    val candidates = remember(source, store != null, allowedPrefixes) {
        if (store == null) emptyList() else PersonRefs.extractMarkdownCandidates(source, allowedPrefixes)
    }
    // Never fire resolution or state-probe requests while a reply is actively streaming.
    if (store != null && !streaming) {
        LaunchedEffect(store, peopleRevision) {
            store.prefetchState()
        }
        if (candidates.isNotEmpty()) {
            LaunchedEffect(store, candidates, peopleRevision) {
                store.ask(candidates)
            }
        }
    }
    val peopleSignature = remember(store, candidates, peopleRevision) {
        if (store == null || candidates.isEmpty()) {
            ""
        } else {
            buildString {
                for (q in candidates) {
                    val p = store.resolved(q) ?: continue
                    append(q).append('\u001F')
                        .append(p.extension).append('\u001F')
                        .append(p.contribution).append('\u001F')
                        .append(p.id).append('\u001F')
                        .append(p.name).append('\u001F')
                        .append(p.avatarUrl.orEmpty()).append('\n')
                }
            }
        }
    }
    val scan = remember(root, source, peopleSignature, allowedPrefixes, store) {
        val resolver: ((String) -> ResolvedPerson?)? = if (store != null && peopleSignature.isNotEmpty()) {
            store::resolved
        } else null
        scanRichTextInlines(root, source, resolver, allowedPrefixes)
    }
    val linkStyles = remember(palette.link) {
        TextLinkStyles(SpanStyle(color = palette.link, fontWeight = FontWeight.Medium, textDecoration = TextDecoration.Underline))
    }
    val codeAnnotator = remember(root, codeInk, palette.inlineCodeFill, copy, selecting) {
        copyingCode(
            root = root,
            ink = codeInk,
            copy = if (selecting) null else copy,
            inlineCodeBackground = palette.inlineCodeFill,
        )
    }
    val onOpenPerson = peopleHost?.onOpenPerson
    val annotator = remember(scan, codeAnnotator, linkStyles, palette.ink, selecting, onOpenPerson) {
        richTextAnnotator(scan, codeAnnotator, linkStyles, palette.ink, selecting, onOpenPerson)
    }
    val (inlineMap, tailArrowWidths) = remember(scan, bodyStyle, type, palette, textMeasurer, density, maxChipWidthPx, store) {
        if (scan.isEmpty) {
            emptyMap<String, InlineTextContent>() to emptyMap<String, Int>()
        } else {
            val allPills = scan.allPersonPills().toList()
            val map = LinkedHashMap<String, InlineTextContent>(scan.fileChips.size + scan.externalLinks.size + allPills.size)
            val arrowWidths = HashMap<String, Int>(scan.externalLinks.size)
            for (chip in scan.fileChips.values) {
                val roleStyle = chip.role.styleOf(bodyStyle, type, palette)
                map[chip.chipId] = buildInlineFileChipContent(
                    path = chip.path,
                    line = chip.line,
                    baseStyle = roleStyle,
                    fallbackStyle = bodyStyle,
                    palette = palette,
                    textMeasurer = textMeasurer,
                    density = density,
                    maxChipWidthPx = maxChipWidthPx,
                )
            }
            for (pill in allPills) {
                val roleStyle = pill.role.styleOf(bodyStyle, type, palette)
                val person = pill.person
                map[pill.pillId] = buildInlinePersonPillContent(
                    name = person.name,
                    baseStyle = roleStyle,
                    fallbackStyle = bodyStyle,
                    palette = palette,
                    textMeasurer = textMeasurer,
                    density = density,
                    maxPillWidthPx = maxChipWidthPx,
                ) { avatarDp ->
                    PersonLookupAvatar(
                        name = person.name,
                        avatarUrl = person.avatarUrl,
                        store = store,
                        size = avatarDp,
                    )
                }
            }
            for (ext in scan.externalLinks.values) {
                val roleStyle = ext.role.styleOf(bodyStyle, type, palette)
                val (content, extraPx) = buildExternalLinkTailContent(
                    lastCluster = ext.lastCluster,
                    baseStyle = roleStyle.copy(fontWeight = roleStyle.fontWeight ?: FontWeight.Medium),
                    fallbackStyle = bodyStyle,
                    palette = palette,
                    textMeasurer = textMeasurer,
                    density = density,
                )
                map[ext.tailId] = content
                arrowWidths[ext.tailId] = extraPx
            }
            map to arrowWidths
        }
    }
    val inlineContent = markdownInlineContent(inlineMap)
    val extendedSpans = markdownExtendedSpans {
        remember(palette.inlineCodeFill, palette.linkUnderline, tailArrowWidths) {
            ExtendedSpans(
                InlineCodePillSpanPainter(palette.inlineCodeFill),
                SoftLinkUnderlineSpanPainter(palette.linkUnderline, tailArrowWidths),
            )
        }
    }
    return PreparedRichTextInlines(inlineContent, extendedSpans, annotator)
}

private data class InlinePillBox(val rect: Rect, val tightLeft: Boolean, val tightRight: Boolean)
private data class SoftUnderlineSeg(val left: Float, val right: Float, val baseline: Float, val bottom: Float)

/** Draws a borderless rounded background pill behind ordinary inline code spans (`PersonaFonts.mono` / `FontFamily.Monospace`). */
internal class InlineCodePillSpanPainter(
    private val defaultFill: Color,
) : ExtendedSpanPainter() {
    override fun decorate(
        span: SpanStyle,
        start: Int,
        end: Int,
        text: AnnotatedString,
        builder: AnnotatedString.Builder,
    ): SpanStyle {
        if ((span.fontFamily != PersonaFonts.mono && span.fontFamily != FontFamily.Monospace) ||
            !span.background.isSpecified || span.background.alpha <= 0f
        ) {
            return span
        }
        builder.addStringAnnotation(INLINE_CODE_BG_TAG, "", start, end)
        return span.copy(background = Color.Unspecified)
    }

    override fun decorate(
        linkAnnotation: LinkAnnotation,
        start: Int,
        end: Int,
        text: AnnotatedString,
        builder: AnnotatedString.Builder,
    ): LinkAnnotation = linkAnnotation

    override fun drawInstructionsFor(layoutResult: TextLayoutResult, color: Color?): SpanDrawInstructions {
        val text = layoutResult.layoutInput.text
        val annotations = text.getStringAnnotations(INLINE_CODE_BG_TAG, 0, text.length)
        if (annotations.isEmpty()) return SpanDrawInstructions {}
        val boxes = buildList<InlinePillBox> {
            for (ann in annotations) {
                val tightLeft = ann.start > 0 && !text[ann.start - 1].isWhitespace()
                val tightRight = ann.end < text.length && !text[ann.end].isWhitespace()
                val rects = layoutResult.getBoundingBoxes(ann.start, ann.end, flattenForFullParagraphs = false)
                rects.forEachIndexed { idx, rect ->
                    add(
                        InlinePillBox(
                            rect = rect,
                            tightLeft = tightLeft && idx == 0,
                            tightRight = tightRight && idx == rects.lastIndex,
                        ),
                    )
                }
            }
        }
        return SpanDrawInstructions {
            val r = RichTextTokens.inlineCodeRadius.toPx()
            val padH = RichTextTokens.inlineCodePadH.toPx()
            val padV = RichTextTokens.inlineCodePadV.toPx()
            val corner = CornerRadius(r, r)
            for (pill in boxes) {
                val leftPad = if (pill.tightLeft) padV else padH
                val rightPad = if (pill.tightRight) padV else padH
                val h = (pill.rect.height - padV * 2f).coerceAtLeast(2f)
                drawRoundRect(
                    color = defaultFill,
                    topLeft = Offset(pill.rect.left - leftPad, pill.rect.top + padV),
                    size = Size(pill.rect.width + leftPad + rightPad, h),
                    cornerRadius = corner,
                )
            }
        }
    }
}

/**
 * Replaces harsh full-opacity underlines on [LinkAnnotation]s with a 1dp soft baseline-offset underline in
 * [underlineColor] (34% / 36% alpha) so CJK bottom strokes stay clear and trailing external micro-arrows stay un-underlined.
 */
internal class SoftLinkUnderlineSpanPainter(
    private val underlineColor: Color,
    private val tailArrowWidths: Map<String, Int>,
) : ExtendedSpanPainter() {
    override fun decorate(
        span: SpanStyle,
        start: Int,
        end: Int,
        text: AnnotatedString,
        builder: AnnotatedString.Builder,
    ): SpanStyle = span

    override fun decorate(
        linkAnnotation: LinkAnnotation,
        start: Int,
        end: Int,
        text: AnnotatedString,
        builder: AnnotatedString.Builder,
    ): LinkAnnotation {
        val styles = linkAnnotation.styles ?: return linkAnnotation
        val base = styles.style ?: return linkAnnotation
        if (base.textDecoration?.contains(TextDecoration.Underline) != true) return linkAnnotation
        builder.addStringAnnotation(SOFT_LINK_UNDERLINE_TAG, "", start, end)
        val updatedStyles = TextLinkStyles(
            style = base.copy(textDecoration = TextDecoration.None),
            focusedStyle = styles.focusedStyle,
            hoveredStyle = styles.hoveredStyle,
            pressedStyle = styles.pressedStyle,
        )
        return when (linkAnnotation) {
            is LinkAnnotation.Url -> LinkAnnotation.Url(
                url = linkAnnotation.url,
                styles = updatedStyles,
                linkInteractionListener = linkAnnotation.linkInteractionListener,
            )
            is LinkAnnotation.Clickable -> LinkAnnotation.Clickable(
                tag = linkAnnotation.tag,
                styles = updatedStyles,
                linkInteractionListener = linkAnnotation.linkInteractionListener,
            )
            else -> linkAnnotation
        }
    }

    override fun drawInstructionsFor(layoutResult: TextLayoutResult, color: Color?): SpanDrawInstructions {
        val text = layoutResult.layoutInput.text
        val annotations = text.getStringAnnotations(SOFT_LINK_UNDERLINE_TAG, 0, text.length)
        if (annotations.isEmpty()) return SpanDrawInstructions {}
        val segments = buildList<SoftUnderlineSeg> {
            for (ann in annotations) {
                val trimRight = text.getStringAnnotations(COMPOSE_INLINE_CONTENT_TAG, ann.start, ann.end)
                    .lastOrNull { it.end == ann.end }
                    ?.let { tailArrowWidths[it.item] ?: 0 } ?: 0
                val rects = layoutResult.getBoundingBoxes(ann.start, ann.end, flattenForFullParagraphs = false)
                rects.forEachIndexed { idx, rect ->
                    val clampedY = rect.center.y.coerceIn(0f, (layoutResult.size.height - 1).coerceAtLeast(0).toFloat())
                    val line = layoutResult.getLineForVerticalPosition(clampedY)
                    val baseline = layoutResult.getLineBaseline(line)
                    val right = if (idx == rects.lastIndex) (rect.right - trimRight).coerceAtLeast(rect.left) else rect.right
                    if (right > rect.left) {
                        add(SoftUnderlineSeg(rect.left, right, baseline, rect.bottom))
                    }
                }
            }
        }
        return SpanDrawInstructions {
            val strokePx = RichTextTokens.linkUnderlineStroke.toPx()
            val offsetPx = RichTextTokens.linkUnderlineOffset.toPx()
            for (seg in segments) {
                val y = (seg.baseline + offsetPx).coerceAtMost(seg.bottom - strokePx * 0.5f)
                drawLine(
                    color = underlineColor,
                    start = Offset(seg.left, y),
                    end = Offset(seg.right, y),
                    strokeWidth = strokePx,
                )
            }
        }
    }
}
