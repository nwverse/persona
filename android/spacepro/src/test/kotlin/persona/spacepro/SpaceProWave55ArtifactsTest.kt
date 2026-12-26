package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Artifact
import persona.core.contracts.ArtifactConfig
import persona.core.contracts.ArtifactDraft
import persona.core.contracts.ArtifactDraftDetailResponse
import persona.core.contracts.ArtifactDraftJsonRequest
import persona.core.contracts.ArtifactDraftPublishRequest
import persona.core.contracts.ArtifactLinkResponse
import persona.core.contracts.ArtifactListResponse
import persona.core.contracts.ArtifactNetworkLevel
import persona.core.contracts.ArtifactOwnerSessionResponse
import persona.core.contracts.ArtifactPermanentDeleteResponse
import persona.core.contracts.ArtifactPreviewTokenResponse
import persona.core.contracts.ArtifactStatus
import persona.core.contracts.ArtifactUpdateRequest
import persona.core.contracts.ArtifactVersion
import persona.core.contracts.ArtifactsApiException
import persona.core.contracts.api.ArtifactsApi
import persona.core.contracts.api.SharingSite
import persona.core.contracts.api.SharingSiteApi
import persona.spacepro.state.SpatialArtifactsCoordinator
import persona.spacepro.state.SpatialArtifactsPolicy
import persona.spacepro.state.SpatialArtifactsReducer
import persona.spacepro.state.SpatialArtifactsState
import kotlin.random.Random

class SpaceProWave55ArtifactsTest {

    private class FakeArtifactsApi : ArtifactsApi {
        var listHandler: suspend () -> ArtifactListResponse = {
            ArtifactListResponse(
                artifacts = listOf(
                    Artifact(artifactId = "a1", title = "Demo", status = ArtifactStatus.Active, revision = 1L),
                    Artifact(artifactId = "a2", title = "Old", status = ArtifactStatus.Revoked, revision = 2L),
                ),
            )
        }
        var revokeHandler: suspend (String, Long) -> Artifact = { id, rev ->
            Artifact(artifactId = id, title = "Demo", status = ArtifactStatus.Revoked, revision = rev + 1L)
        }
        var republishHandler: suspend (String, Long, Int) -> Artifact = { id, rev, _ ->
            Artifact(artifactId = id, title = "Old", status = ArtifactStatus.Active, revision = rev + 1L)
        }
        var deleteHandler: suspend (String, Long) -> ArtifactPermanentDeleteResponse = { id, _ ->
            ArtifactPermanentDeleteResponse(artifactId = id, deleted = true)
        }

        override suspend fun getConfig() = ArtifactConfig()
        override suspend fun listArtifacts() = listHandler()
        override suspend fun getArtifactLink(id: String) = ArtifactLinkResponse()
        override suspend fun mintPreviewToken(id: String) = ArtifactPreviewTokenResponse()
        override suspend fun updateArtifact(id: String, patch: ArtifactUpdateRequest) = Artifact(artifactId = id)
        override suspend fun listVersions(id: String): List<ArtifactVersion> = emptyList()
        override suspend fun restoreVersion(id: String, version: Int, expectedRevision: Long) = Artifact(artifactId = id)
        override suspend fun revokeArtifact(id: String, expectedRevision: Long) = revokeHandler(id, expectedRevision)
        override suspend fun republishArtifact(id: String, expectedRevision: Long, expiresInDays: Int) =
            republishHandler(id, expectedRevision, expiresInDays)
        override suspend fun listDrafts(): List<ArtifactDraft> = emptyList()
        override suspend fun getDraft(draftId: String) = ArtifactDraftDetailResponse()
        override suspend fun createDraftJson(request: ArtifactDraftJsonRequest) = ArtifactDraftDetailResponse()
        override suspend fun createDraftUpload(
            bytes: ByteArray,
            contentType: String,
            title: String,
            summary: String?,
            networkLevel: ArtifactNetworkLevel?,
            allowDownloads: Boolean?,
            expiresInDays: Int?,
            targetArtifactId: String?,
            draftId: String?,
        ) = ArtifactDraftDetailResponse()
        override suspend fun publishDraft(draftId: String, request: ArtifactDraftPublishRequest) = Artifact()
        override suspend fun declineDraft(draftId: String, expectedRevision: Long) = ArtifactDraft()
        override suspend fun mintOwnerSession(artifactId: String) = ArtifactOwnerSessionResponse()
        override suspend fun permanentDeleteArtifact(id: String, expectedRevision: Long) = deleteHandler(id, expectedRevision)
    }

    private class FakeSharingSiteApi : SharingSiteApi {
        var siteValue = SharingSite(origin = "https://share.example.com", canEdit = true, ready = true)
        override suspend fun site() = siteValue
        override suspend fun setSite(origin: String): SharingSite {
            siteValue = siteValue.copy(origin = origin)
            return siteValue
        }
    }

    @Test
    fun policyValidatesSharingOriginsAndRedactsSecrets() {
        assertTrue(SpatialArtifactsPolicy.isValidSharingOrigin(""))
        assertTrue(SpatialArtifactsPolicy.isValidSharingOrigin("https://share.example.com"))
        assertTrue(SpatialArtifactsPolicy.isValidSharingOrigin("http://localhost:18662"))
        assertTrue(SpatialArtifactsPolicy.isValidSharingOrigin("http://[::1]:18662"))
        assertFalse(SpatialArtifactsPolicy.isValidSharingOrigin("http://example.com"))
        assertFalse(SpatialArtifactsPolicy.isValidSharingOrigin("https://share.example.com/subpath"))
        assertFalse(SpatialArtifactsPolicy.isValidSharingOrigin("https://share.example.com?a=1"))
        val multiCookie = SpatialArtifactsPolicy.redact("Cookie: sid=SECRET1; other=SECRET2").orEmpty()
        assertFalse(multiCookie.contains("SECRET1"))
        assertFalse(multiCookie.contains("SECRET2"))
    }

    @Test
    fun coordinatorSupportsLifecycleUnsupportedAndCommitFencing() = runBlocking {
        val api = FakeArtifactsApi()
        val sharing = FakeSharingSiteApi()
        val coordinator = SpatialArtifactsCoordinator({ api }, { sharing }, { 1L })

        coordinator.refresh()
        assertTrue(coordinator.state.value.loaded)
        assertEquals(listOf("a1", "a2"), coordinator.state.value.artifacts.map { it.artifactId })

        assertTrue(coordinator.revokeArtifact("a1"))
        assertEquals(ArtifactStatus.Revoked, coordinator.state.value.artifacts.first { it.artifactId == "a1" }.status)

        assertTrue(coordinator.republishArtifact("a2"))
        assertEquals(ArtifactStatus.Active, coordinator.state.value.artifacts.first { it.artifactId == "a2" }.status)

        // Permanent delete refuses Active artifacts (docs/server/web-publishing.md:348).
        assertFalse(coordinator.deleteArtifact("a2"))
        assertEquals(SpatialArtifactsPolicy.ERROR_NOT_REVOKED, coordinator.state.value.errorKey)

        assertFalse(coordinator.updateSharingOrigin("http://bad.example.com"))
        assertEquals(SpatialArtifactsPolicy.ERROR_INVALID_ORIGIN, coordinator.state.value.errorKey)
        assertTrue(coordinator.updateSharingOrigin("https://ok.example.com"))
        assertEquals("https://ok.example.com", coordinator.state.value.sharingSite?.origin)

        // Mid-mutation refresh cannot resurrect a deleted artifact.
        val started = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        api.listHandler = {
            started.complete(Unit)
            gate.await()
            ArtifactListResponse(artifacts = listOf(Artifact(artifactId = "a1", title = "Ghost")))
        }
        val staleRefresh = async { coordinator.refresh() }
        started.await()
        assertTrue(coordinator.deleteArtifact("a1"))
        gate.complete(Unit)
        staleRefresh.await()
        assertFalse(coordinator.state.value.artifacts.any { it.artifactId == "a1" })
        assertFalse(coordinator.state.value.loading)

        // 404 from listArtifacts degrades cleanly to unsupported.
        api.listHandler = { throw ArtifactsApiException("not_found", "missing", 404) }
        coordinator.refresh()
        assertFalse(coordinator.state.value.supported)
    }

    @Test
    fun seededReducerDeduplicatesAndIsolatesGenerations() {
        val rng = Random(55_055L)
        var state = SpatialArtifactsState(hubGeneration = 9L)
        repeat(200) { step ->
            val items = listOf(
                Artifact(artifactId = "a-${step % 3}", title = "T", status = if (rng.nextBoolean()) ArtifactStatus.Active else ArtifactStatus.Revoked),
                Artifact(artifactId = "a-${step % 3}", title = "Dup"),
            )
            state = SpatialArtifactsReducer.applyLoaded(state, 9L, items, false, null, false)
            assertEquals(1, state.artifacts.size)
            assertEquals(state, SpatialArtifactsReducer.applyDeleted(state, 999L, state.artifacts.first().artifactId))
        }
    }
}
