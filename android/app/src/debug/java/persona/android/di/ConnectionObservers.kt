package persona.android.di

import android.content.Context
import android.util.Log
import androidx.core.content.edit
import persona.core.data.ShadowSyncDriverAdapter
import persona.core.hub.ConnectionObserver

internal object ConnectionObservers {
    private const val PREFS = "debug-sync"
    private const val KEY = "shadow"
    private const val TAG = "PersonaCoreShadow"

    fun persist(context: Context, enabled: Boolean) {
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit { putBoolean(KEY, enabled) }
        Log.i(TAG, "sync selection saved; applies to new connections")
    }

    fun create(context: Context): ConnectionObserver? = runCatching {
        if (!context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getBoolean(KEY, false)) return null
        ShadowSyncDriverAdapter(sink = { Log.w(TAG, it.toString()) }, progress = { compared, mismatches ->
            Log.i(TAG, "sync compared=$compared mismatches=$mismatches")
        })
    }.getOrNull()
}
