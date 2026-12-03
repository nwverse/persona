package persona.spacepro.remote

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.io.File
import java.nio.ByteBuffer
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.GeneralSecurityException
import java.security.KeyStore
import java.security.MessageDigest
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put

/** Unsent composer text and quotes survive a new browser origin only within their native pairing. */
class WorkspaceDraftStore private constructor(
    private val directory: File,
    private val encryptionKey: SecretKey,
) : HubWebDrafts {
    private class Entry(val key: String, val value: String?, val changedAt: Long)

    override fun snapshot(): String = synchronized(lock) {
        buildJsonObject {
            for (file in records()) {
                val entry = read(file) ?: continue
                entry.value?.let { put(entry.key, it) }
            }
        }.toString()
    }

    override fun applyChange(body: String) {
        val entry = parse(body)
        // A WebView uses its monotonic clock relative to the epoch, in microseconds. Reject distant future stamps
        // that would make a key impossible to update. A late close request can arrive after a newer edit or send.
        require(entry.changedAt in 1..(System.currentTimeMillis() + 60_000) * 1000)
        synchronized(lock) {
            val file = File(directory, hash(entry.key) + ".draft")
            val previous = if (file.isFile) read(file) else null
            if (previous != null && previous.changedAt >= entry.changedAt) return
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.ENCRYPT_MODE, encryptionKey)
            cipher.updateAAD(aad(file))
            val encrypted = cipher.doFinal(body.toByteArray(Charsets.UTF_8))
            // A crash can leave only an ignored temporary record. Rename publishes the complete authenticated entry.
            val temporary = Files.createTempFile(directory.toPath(), "edit-", ".tmp")
            try {
                Files.newOutputStream(temporary).use { stream ->
                    stream.write(cipher.iv)
                    stream.write(encrypted)
                }
                Files.move(temporary, file.toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
            } finally {
                Files.deleteIfExists(temporary)
            }
            prune(file)
        }
    }

    private fun records(): List<File> = directory.listFiles { _, name -> name.endsWith(".draft") }?.toList()
        ?: error("Draft directory unavailable")

    private fun aad(file: File) = (directory.name + "/" + file.name).toByteArray(Charsets.UTF_8)

    private fun read(file: File): Entry? {
        if (file.length() !in 28L..(HubWebDrafts.MAX_BODY_BYTES + 28L)) return null
        val bytes = file.readBytes()
        return try {
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.DECRYPT_MODE, encryptionKey, GCMParameterSpec(128, bytes, 0, 12))
            cipher.updateAAD(aad(file))
            parse(String(cipher.doFinal(bytes, 12, bytes.size - 12), Charsets.UTF_8))
        } catch (_: GeneralSecurityException) {
            null
        } catch (_: IllegalArgumentException) {
            null
        }
    }

    private fun prune(current: File) {
        // Browser quotas already evict whole conversations. Also bound tombstones from clears and space used by
        // multiple windows that have not all seen each other's evictions.
        val files = records()
        var count = files.size
        var total = files.sumOf(File::length)
        for (file in files.filter { it != current }.sortedBy(File::lastModified)) {
            if (count <= 200 && total <= 8 * 1024 * 1024) break
            val size = file.length()
            if (Files.deleteIfExists(file.toPath())) { total -= size; count-- }
        }
    }

    companion object {
        private val lock = Any()
        private const val KEY_ALIAS = "persona.spacepro.workspace-drafts.v1"

        fun open(context: Context, hubId: String, pairedCredential: String): WorkspaceDraftStore = synchronized(lock) {
            val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
            val key = store.getKey(KEY_ALIAS, null) as? SecretKey ?: KeyGenerator.getInstance(
                KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore",
            ).run {
                init(KeyGenParameterSpec.Builder(KEY_ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                    .setKeySize(256).setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                    .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build())
                generateKey()
            }
            forKey(File(context.noBackupFilesDir, "workspace-drafts"), hubId, pairedCredential, key)
        }

        /** The same disk implementation with a supplied AES key for desktop JVM integration tests. */
        internal fun forKey(root: File, hubId: String, pairedCredential: String, encryptionKey: SecretKey): WorkspaceDraftStore {
            require(hubId.isNotBlank() && pairedCredential.isNotBlank())
            // A Hub can be reached on different physical endpoints. Its verified id and this particular pairing
            // select the partition, so neither a URL change nor a different Hub using the same route mixes drafts.
            val digest = MessageDigest.getInstance("SHA-256")
            for (component in listOf(hubId, pairedCredential)) {
                val bytes = component.toByteArray(Charsets.UTF_8)
                digest.update(ByteBuffer.allocate(4).putInt(bytes.size).array())
                digest.update(bytes)
            }
            val directory = File(root, hex(digest.digest()))
            Files.createDirectories(directory.toPath())
            return WorkspaceDraftStore(directory, encryptionKey)
        }

        private fun parse(body: String): Entry {
            require(body.toByteArray(Charsets.UTF_8).size <= HubWebDrafts.MAX_BODY_BYTES)
            val obj = Json.parseToJsonElement(body) as? JsonObject ?: throw IllegalArgumentException()
            require(obj.keys == setOf("key", "value", "changedAt"))
            val name = obj["key"] as? JsonPrimitive
            require(name != null && name.isString)
            val key = name.content
            val colon = key.indexOf(':')
            require(colon > 0 && key.substring(0, colon) in setOf("draft", "quote") &&
                key.length - colon - 1 in 1..1024 && key.none { it.code < 32 || it.code == 127 })
            val value = obj["value"] as? JsonPrimitive ?: throw IllegalArgumentException()
            require(value === JsonNull || value.isString)
            val stamp = obj["changedAt"] as? JsonPrimitive
            require(stamp != null && !stamp.isString)
            return Entry(key, if (value === JsonNull) null else value.content, requireNotNull(stamp.longOrNull))
        }

        private fun hash(value: String) = hex(MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8)))
        private fun hex(bytes: ByteArray) = java.util.HexFormat.of().formatHex(bytes)
    }
}
