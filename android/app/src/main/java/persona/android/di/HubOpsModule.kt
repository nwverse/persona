package persona.android.di

import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import javax.inject.Singleton
import persona.android.AppText
import persona.android.R
import persona.core.contracts.api.ExtensionMarketSettings
import persona.core.contracts.api.HubOpsApi
import persona.core.hub.HttpHubOpsRepository
import persona.core.hub.HubError
import persona.core.hub.HubFailure

@Module
@InstallIn(SingletonComponent::class)
object HubOpsModule {
    @Provides
    @Singleton
    fun hubOps(runtime: ConnectionRuntime): HubOpsApi = RoutedHubOpsApi(runtime)
}

private class RoutedHubOpsApi(
    private val runtime: ConnectionRuntime,
) : HubOpsApi {
    private fun api(): HubOpsApi {
        val data = runtime.scopedData.value
            ?: throw HubFailure(HubError.NoNetwork, AppText.get(R.string.app_error_pair_first), retryable = false)
        return HttpHubOpsRepository(
            connection = runtime.connectionFor(data),
            isCurrent = { runtime.scopedData.value === data },
        )
    }

    override suspend fun listBackups() = api().listBackups()

    override suspend fun backupScope(path: String?) = api().backupScope(path)

    override suspend fun backupEntries(id: String, path: String?) = api().backupEntries(id, path)

    override suspend fun applyBackup(id: String) = api().applyBackup(id)

    override suspend fun saveBackupSettings(directory: String?, retain: Int?) =
        api().saveBackupSettings(directory, retain)

    override suspend fun getExtensionMarketSettings(manager: String) =
        api().getExtensionMarketSettings(manager)

    override suspend fun setExtensionMarketSettings(manager: String, settings: ExtensionMarketSettings) =
        api().setExtensionMarketSettings(manager, settings)
}
