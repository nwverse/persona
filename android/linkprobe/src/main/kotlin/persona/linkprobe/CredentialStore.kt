package persona.linkprobe

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import androidx.core.content.edit
import java.security.KeyStore
import java.util.Base64
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/** The link credential, sealed with a key that never leaves the Android Keystore. */
class CredentialStore(context: Context) : LinkStore {
    private val preferences = context.getSharedPreferences("credential", Context.MODE_PRIVATE)

    /** Whether there is one, without opening it. */
    val present: Boolean get() = preferences.contains(KEY)

    private fun key(): SecretKey {
        val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (store.getKey(ALIAS, null) as? SecretKey)?.let { return it }
        return KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore").run {
            init(KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM).setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build())
            generateKey()
        }
    }

    @Synchronized override fun load(): LinkConfig? {
        val sealed = preferences.getString(KEY, null) ?: return null
        return runCatching {
            val bytes = Base64.getDecoder().decode(sealed)
            val cipher = Cipher.getInstance(TRANSFORM).apply { init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, bytes, 0, IV)) }
            LinkConfig.decode(cipher.doFinal(bytes, IV, bytes.size - IV).decodeToString())
        }.getOrNull()
    }

    @Synchronized override fun save(config: LinkConfig) {
        val cipher = Cipher.getInstance(TRANSFORM).apply { init(Cipher.ENCRYPT_MODE, key()) }
        val sealed = cipher.iv + cipher.doFinal(config.encode().encodeToByteArray())
        preferences.edit(commit = true) { putString(KEY, Base64.getEncoder().encodeToString(sealed)) }
    }

    @Synchronized override fun clear() = preferences.edit(commit = true) { remove(KEY) }

    private companion object {
        const val ALIAS = "link-credential"
        const val KEY = "sealed"
        const val TRANSFORM = "AES/GCM/NoPadding"
        const val IV = 12
    }
}
