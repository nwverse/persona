package persona.spacepro.photo

import persona.core.domain.ComposerMessage
import persona.core.domain.MessageText
import persona.core.domain.messageText

/** Whether the composer may send: words or a ready photo, and no photo still on its way or failed. */
enum class SendGate {
    Ready,
    Empty,
    PhotosNotReady,
}

/**
 * The message a headset photo rides in, written exactly as the phone's composer writes it
 * (docs/protocol/protocol.md, `<attached_images>`), and read back for the transcript.
 */
object PhotoMessage {
    /**
     * The English photo-only stand-in, used until a photo is attached with the app's language at hand. Wire data the
     * phone and web composers recognise (`ChatComposerState.composerPhotoStandIns`), not interface copy.
     */
    const val ENGLISH_PHOTO_ONLY = "Please look at the image" // i18n-ignore: wire data other clients match

    /**
     * [words], then the photos' paths on the computer in an `<attached_images>` block. With no words the message
     * says [photosOnly], one of the stand-in phrases the phone and web composers draw as a photo-only row.
     */
    fun compose(words: String, remotePaths: List<String>, photosOnly: String): String =
        ComposerMessage.text(words, remotePaths, emptyList(), photosOnly = photosOnly)

    /** What a message's row shows: the words without the image block, and the photo paths it carried. */
    fun shown(raw: String): MessageText = messageText(raw, files = false)

    fun canSend(draft: String, photos: List<PendingPhoto>): SendGate = when {
        photos.any { it.busy || it.state is PhotoState.Failed } -> SendGate.PhotosNotReady
        draft.isNotBlank() || photos.any { it.state is PhotoState.Ready } -> SendGate.Ready
        else -> SendGate.Empty
    }
}
