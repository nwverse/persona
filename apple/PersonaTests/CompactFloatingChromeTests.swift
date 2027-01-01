import Foundation
import PersonaModuleAPI
import PersonaWire
import SwiftUI
import Testing
@testable import Persona

struct CompactFloatingChromeTests {
    private func baseInputs(
        preferenceEnabled: Bool = true,
        isCompactWidth: Bool = true
    ) -> CompactFloatingChromeInputs {
        CompactFloatingChromeInputs(
            preferenceEnabled: preferenceEnabled,
            isCompactWidth: isCompactWidth
        )
    }

    @Test func preferenceDefaultsDisabledAndIsOptIn() {
        #expect(CompactFloatingChromePrefs.enabledKey == "chat.compactFloatingChrome")
        #expect(CompactFloatingChromePrefs.enabledByDefault == false)
        var state = CompactFloatingChromeState()
        let disabled = baseInputs(preferenceEnabled: CompactFloatingChromePrefs.enabledByDefault, isCompactWidth: true)
        #expect(!disabled.isEligible)
        #expect(state.mode(for: disabled) == .expanded)
        #expect(!state.isCollapsed(for: disabled))
        let disabledDrag = state.recordDrag(delta: 80, userDragging: true, inputs: disabled)
        #expect(!disabledDrag)

        let enabled = baseInputs(preferenceEnabled: true, isCompactWidth: true)
        #expect(enabled.isEligible)
        #expect(state.mode(for: enabled) == .floatingPill)
        #expect(state.isCollapsed(for: enabled))
    }

    @Test func regularWidthAndNonStandardChatPosturesNeverEnableFloatingChrome() {
        let regular = baseInputs(preferenceEnabled: true, isCompactWidth: false)
        #expect(!regular.isEligible)
        #expect(CompactFloatingChromeState().mode(for: regular) == .expanded)

        var background = baseInputs(); background.isBackgroundActivity = true
        #expect(!background.isEligible)

        var subagent = baseInputs(); subagent.isViewingSubagent = true
        #expect(!subagent.isEligible)

        var call = baseInputs(); call.isInVoiceCall = true
        #expect(!call.isEligible)

        var hosted = baseInputs(); hosted.isHostedSheet = true
        #expect(!hosted.isEligible)

        var filesPane = baseInputs(); filesPane.isChatPane = false
        #expect(!filesPane.isEligible)

        var picking = baseInputs(); picking.isPickMode = true
        #expect(!picking.isEligible)

        var sideBars = baseInputs(); sideBars.isSideBars = true
        #expect(!sideBars.isEligible)
    }

    @Test func assistantTopBarFloatingGateRequiresCompactActiveConversation() {
        #expect(CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: true, sidebarIsColumn: false, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: false, isCompactWidth: true, sidebarIsColumn: false, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: false, sidebarIsColumn: false, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: true, sidebarIsColumn: true, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: true, sidebarIsColumn: false, hasConversationKey: false
        ))
    }

    @Test func entersCollapsedAndStaysExpandedForDraftFocusAttachmentsOrBlockingCards() {
        let state = CompactFloatingChromeState()
        let idle = baseInputs()
        #expect(state.mode(for: idle) == .floatingPill)
        #expect(state.isCollapsed(for: idle))

        var focused = idle; focused.isFocused = true
        #expect(state.mode(for: focused) == .expanded)

        var draft = idle; draft.hasDraft = true
        #expect(state.mode(for: draft) == .expanded)

        var attachments = idle; attachments.hasAttachments = true
        #expect(state.mode(for: attachments) == .expanded)

        var dictating = idle; dictating.isDictating = true
        #expect(state.mode(for: dictating) == .expanded)

        var mention = idle; mention.hasMentionMenu = true
        #expect(state.mode(for: mention) == .expanded)

        var blocking = idle; blocking.hasBlockingFooterContent = true
        #expect(state.mode(for: blocking) == .expanded)

        var attach = idle; attach.attachPresented = true
        #expect(state.mode(for: attach) == .expanded)
    }

    @Test func dragAutoCollapseRespectsThresholdGracePeriodAndDraftProtection() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var state = CompactFloatingChromeState()
        let idle = baseInputs()

        // Tap 💬 to expand manually.
        state.expandManually(now: t0)
        #expect(state.mode(for: idle) == .expanded)

        // During grace interval (keyboard rising), even large scroll deltas do not collapse.
        let duringGrace = state.recordDrag(delta: 40, userDragging: true, inputs: idle, now: t0.addingTimeInterval(0.1))
        #expect(!duringGrace)
        #expect(state.manuallyExpanded)

        // Programmatic / non-user scroll (bounce settle) never collapses.
        let afterGrace = t0.addingTimeInterval(CompactFloatingChromeState.expandGraceInterval + 0.05)
        let programmatic = state.recordDrag(delta: 60, userDragging: false, inputs: idle, now: afterGrace)
        #expect(!programmatic)
        #expect(state.manuallyExpanded)

        // Small jitter drags below 24pt threshold do not collapse.
        state.beginDrag()
        let small1 = state.recordDrag(delta: 10, userDragging: true, inputs: idle, now: afterGrace)
        let small2 = state.recordDrag(delta: -10, userDragging: true, inputs: idle, now: afterGrace)
        #expect(!small1)
        #expect(!small2)
        #expect(state.manuallyExpanded)

        // With an unsent draft, dragging past threshold never collapses.
        var withDraft = idle; withDraft.hasDraft = true
        let draftDrag = state.recordDrag(delta: 30, userDragging: true, inputs: withDraft, now: afterGrace)
        #expect(!draftDrag)
        #expect(state.manuallyExpanded)

        // Crossing 24pt cumulative drag with empty draft collapses smoothly.
        let crossed = state.recordDrag(delta: 6, userDragging: true, inputs: idle, now: afterGrace)
        #expect(crossed)
        #expect(!state.manuallyExpanded)
        #expect(state.isCollapsed(for: idle))

        // Further dragging while already collapsed stays collapsed without flickering.
        let alreadyCollapsed = state.recordDrag(delta: 50, userDragging: true, inputs: idle, now: afterGrace.addingTimeInterval(1))
        #expect(!alreadyCollapsed)
        #expect(state.isCollapsed(for: idle))
    }

    @MainActor @Test func onlyTheLatestVisibleExpansionCanTakeFocus() async throws {
        let controller = CompactFloatingController()
        controller.expandAndFocus()
        let first = try #require(controller.pendingFocusRequest)
        #expect(controller.manuallyExpanded && !controller.reservesFooterSpace)
        controller.expandAndFocus()
        let second = try #require(controller.pendingFocusRequest)
        #expect(await !controller.focusAfterExpansion(first))
        #expect(await controller.focusAfterExpansion(second))
        #expect(controller.reservesFooterSpace)
        #expect(await !controller.focusAfterExpansion(second))

        controller.expandAndFocus()
        let interrupted = try #require(controller.pendingFocusRequest)
        controller.expandAndAttach()
        #expect(await !controller.focusAfterExpansion(interrupted))
        #expect(controller.pendingAttachRequest != nil)
        #expect(controller.reservesFooterSpace)
        controller.resetForConversationSwitch()
        controller.expandAndFocus()
        let stale = try #require(controller.pendingFocusRequest)
        controller.resetForConversationSwitch()
        #expect(await !controller.focusAfterExpansion(stale))
        #expect(!controller.manuallyExpanded)
    }

    @MainActor @Test func dragRequiresTwentyFourPointsAndAnIdleComposer() throws {
        let now = Date.now
        let afterGrace = now.addingTimeInterval(0.36)
        let controller = CompactFloatingController()
        controller.expandAndFocus(now: now)
        let request = try #require(controller.pendingFocusRequest)
        for field in [\CompactFloatingChromeInputs.isFocused, \.hasDraft, \.hasAttachments,
                      \.isDictating, \.hasMentionMenu, \.attachPresented, \.hasBlockingFooterContent] {
            var inputs = baseInputs()
            inputs[keyPath: field] = true
            let crossed = controller.state.recordDrag(delta: 24, userDragging: true, inputs: inputs, now: afterGrace)
            #expect(!crossed)
            #expect(controller.state.dragAccumulated == 0)
        }
        let idle = baseInputs()
        controller.state.recordDrag(delta: 23, userDragging: true, inputs: idle, now: afterGrace)
        #expect(controller.manuallyExpanded)
        controller.state.recordDrag(delta: 1, userDragging: true, inputs: idle, now: afterGrace)
        #expect(!controller.manuallyExpanded)
        #expect(!controller.takeFocus(request))
    }

    @Test func focusEndedCollapsesEmptyComposerAfterGraceWindow() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var state = CompactFloatingChromeState()
        let idle = baseInputs()

        state.expandManually(now: t0)
        // Before grace window expires: does not snap shut while UIKit focus is still activating.
        let beforeGrace = state.handleFocusOrDraftSettled(inputs: idle, now: t0.addingTimeInterval(0.1))
        #expect(!beforeGrace)
        #expect(state.manuallyExpanded)

        let afterGrace = t0.addingTimeInterval(CompactFloatingChromeState.expandGraceInterval + 0.1)
        // Still focused or with draft: stays expanded.
        var focused = idle; focused.isFocused = true
        let whileFocused = state.handleFocusOrDraftSettled(inputs: focused, now: afterGrace)
        #expect(!whileFocused)
        var attachOpen = idle; attachOpen.attachPresented = true
        let whileAttach = state.handleFocusOrDraftSettled(inputs: attachOpen, now: afterGrace)
        #expect(!whileAttach)

        // Once unfocused, empty draft, and attach/dictation closed: collapses cleanly.
        let settled = state.handleFocusOrDraftSettled(inputs: idle, now: afterGrace)
        #expect(settled)
        #expect(state.isCollapsed(for: idle))
    }

    @MainActor @Test func offlineConnectionButtonOnlyAppearsWhenNotOnline() {
        #expect(!CompactFloatingChromeState.showsOfflineConnectionButton(connection: .online))
        for phase in [
            ConnectionStatus.Phase.waitingForNetwork,
            .connecting,
            .updating,
            .rejected,
            .appTooOld,
            .hubTooOld,
        ] {
            #expect(CompactFloatingChromeState.showsOfflineConnectionButton(connection: phase))
        }
    }

    @Test func compactFloatingTopBarsUseHistoryMarkOnPhoneHeaderAndOmitContextRing() throws {
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let topBarSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantTopBar.swift"),
            encoding: .utf8
        )
        let compactStart = try #require(topBarSource.range(of: "private func compactFloatingTopBar()"))
        let subtitleStart = try #require(topBarSource.range(of: "static func showsWorkingSubtitle("))
        let compactBody = String(topBarSource[compactStart.lowerBound..<subtitleStart.lowerBound])
        #expect(compactBody.contains("usesPhoneChatHeader"))
        #expect(compactBody.contains("CompactFloatingHistoryMarkLabel()"))
        #expect(compactBody.contains("Theme.Icon.sidebarMenu"))
        #expect(compactBody.contains("CompactFloatingOfflineStatus("))
        #expect(!compactBody.contains("CompactFloatingSessionContextRing"))
        #expect(!compactBody.contains("assistant-top-context"))

        let chatSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ChatView.swift"),
            encoding: .utf8
        )
        let agentStart = try #require(chatSource.range(of: "func agentCompactFloatingTopBar()"))
        let titleStart = try #require(chatSource.range(of: "var compactTitleControl:"))
        let agentBody = String(chatSource[agentStart.lowerBound..<titleStart.lowerBound])
        #expect(agentBody.contains("CompactFloatingOfflineStatus("))
        #expect(agentBody.contains("showsOverview: showOverview"))
        #expect(agentBody.contains("overviewID: \"chat-top-info\""))
        #expect(agentBody.contains("overviewUI.openOverview()"))
        #expect(!agentBody.contains("CompactFloatingTintedCircleButton"))
        #expect(!agentBody.contains("chat-top-files"))
        #expect(agentBody.contains(".connectionDetails($showLink)"))
        #expect(!agentBody.contains("CompactFloatingSessionContextRing"))
        #expect(!agentBody.contains("chat-top-context"))

        let compactChromeSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/CompactFloatingChrome.swift"),
            encoding: .utf8
        )
        #expect(compactChromeSource.contains("HistoryMark()"))
        #expect(compactChromeSource.contains("Theme.Icon.info"))
        #expect(compactChromeSource.contains("String(localized: \"Session Info\")"))
        #expect(!compactChromeSource.contains("CompactFloatingTintedCircleButton"))
        #expect(!compactChromeSource.contains("CompactContextRingButton"))
        #expect(!compactChromeSource.contains("CompactFloatingSessionContextRing"))
        #expect(!compactChromeSource.contains("CompactContextRingTone"))
    }

    @Test func scrollMetricsAccountForSafeBottomAndClampNegativeInsets() {
        #expect(CompactFloatingChromeMetrics.topScrollRoom == Theme.Size.avatarXL)
        #expect(CompactFloatingChromeMetrics.bottomScrollClearance(safeBottom: 34) == 34 + Theme.Size.tapTarget + Theme.Space.m)
        #expect(CompactFloatingChromeMetrics.bottomScrollClearance(safeBottom: -10) == Theme.Size.tapTarget + Theme.Space.m)
    }

    @MainActor @Test func controllerConsumesExpandTriggersOnceAndResetsOnSwitch() {
        let controller = CompactFloatingController()
        controller.expandAndFocus()
        let focusID = controller.pendingFocusRequest
        #expect(focusID != nil)
        #expect(controller.state.manuallyExpanded)
        #expect(controller.takeFocus(focusID!))
        #expect(!controller.takeFocus(focusID!))

        controller.expandAndAttach()
        let attachID = controller.pendingAttachRequest
        #expect(attachID != nil)
        #expect(controller.takeAttach(attachID!))
        #expect(!controller.takeAttach(attachID!))

        controller.expandAndDictate()
        let dictReq = controller.pendingDictationRequest
        #expect(dictReq != nil)
        #expect(controller.takeDictation(dictReq!))
        #expect(!controller.takeDictation(dictReq!))

        controller.hasDraft = true
        controller.hasAttachments = true
        controller.isDictating = true
        controller.isAttachPresented = true
        controller.resetForConversationSwitch()
        #expect(!controller.state.manuallyExpanded)
        #expect(!controller.hasDraft)
        #expect(!controller.hasAttachments)
        #expect(!controller.isDictating)
        #expect(!controller.isAttachPresented)
        #expect(controller.pendingFocusRequest == nil)
        #expect(controller.pendingAttachRequest == nil)
        #expect(controller.pendingDictationRequest == nil)
    }

    @Test func foldedDuoCompactRailGateActivatesStrictlyOnFoldedCoverScreen() {
        // Folded iPhone Duo cover screen (trailing and 180-degree rotated leading edges) with opt-in enabled.
        #expect(CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 466
        ))
        #expect(CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: true,
            railEdge: .leading,
            windowWidth: 466
        ))

        // Preference disabled never activates.
        #expect(!CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: false,
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 466
        ))

        // Ordinary compact iPhone keeps top-left floating capsule.
        #expect(!CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: true,
            railEdge: nil,
            windowWidth: 393
        ))

        // Unfolded iPhone Duo (portrait 669 pt & landscape 951 pt) never triggers.
        #expect(!CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: false,
            railEdge: nil,
            windowWidth: 669
        ))
        #expect(!CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: false,
            railEdge: .trailing,
            windowWidth: 951
        ))

        // iPad and boundary/invalid widths never trigger.
        #expect(!CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: false,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 375
        ))
        #expect(!CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: Theme.Shell.outerDisplayWidest
        ))
    }

    @MainActor @Test func foldedDuoCompactRailGeometryScrollRoomAndDrawerFadeAlignWithCodexRail() throws {
        // Aligns global Y with TabSwitchLayout.systemBarTop (174 pt) regardless of AssistantDrawerLayout top padding.
        let topClearance = DuoFoldedCodexDrawerLayout.railTopClearance(windowWidth: 466)
        #expect(topClearance == Theme.Shell.systemBarTopOuter)
        #expect(CompactFloatingFoldedRailLayout.topOffset(windowWidth: 466, containerTopPad: 0) == topClearance)
        #expect(CompactFloatingFoldedRailLayout.topOffset(windowWidth: 466, containerTopPad: SplitTopPadState.minimum) == topClearance - SplitTopPadState.minimum)
        #expect(CompactFloatingFoldedRailLayout.topOffset(windowWidth: 466, containerTopPad: -12) == topClearance)
        #expect(CompactFloatingFoldedRailLayout.topOffset(windowWidth: 466, containerTopPad: .nan) == topClearance)
        #expect(CompactFloatingFoldedRailLayout.topOffset(windowWidth: 466, containerTopPad: topClearance + 40) == 0)

        // Folded Duo vertical rail removes top-left capsule obstruction so top scroll room drops to modest breathing room.
        #expect(CompactFloatingChromeMetrics.topScrollRoom(hasVerticalRail: false) == Theme.Size.avatarXL)
        #expect(CompactFloatingChromeMetrics.topScrollRoom(hasVerticalRail: true) == Theme.Space.s)

        // Agent chats under vertical side bars stay ineligible unless folded Duo rail is active.
        var sideBarAgent = baseInputs()
        sideBarAgent.isSideBars = true
        #expect(!sideBarAgent.isEligible)
        sideBarAgent.hasFoldedDuoRail = true
        #expect(sideBarAgent.isEligible)

        // Vertical rail controls preserve >= 44 pt HIG tap targets and match 48 pt system bar geometry.
        let railMetrics = ChromeCircleMetrics.compactFloatingRail()
        #expect(railMetrics.diameter == Theme.Shell.systemBarItem)
        #expect(railMetrics.geometry.effectiveTapTarget >= Theme.Size.tapTarget)

        // Closed-state rail fades cleanly via ShellRailDrawerFade as DuoFoldedCodexRailOverlay opens.
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 0) == 1)
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 1) == 0)
        #expect(DuoFoldedCodexDrawerLayout.closedRailScale(progress: 0.5, reduceMotion: false) < 1)
        #expect(DuoFoldedCodexDrawerLayout.closedRailScale(progress: 0.5, reduceMotion: true) == 1)

        // Both Persona and Agent compact floating top bars route through CompactFloatingTopChrome + ShellRailDrawerFade.
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let compactChromeSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/CompactFloatingChrome.swift"),
            encoding: .utf8
        )
        #expect(compactChromeSource.contains("struct CompactFloatingFoldedRail<"))
        #expect(compactChromeSource.contains(".modifier(ShellRailDrawerFade())"))

        let topBarSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantTopBar.swift"),
            encoding: .utf8
        )
        #expect(topBarSource.contains("CompactFloatingTopChrome("))

        let chatSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ChatView.swift"),
            encoding: .utf8
        )
        #expect(chatSource.contains("CompactFloatingTopChrome("))
    }

    private func headerPlacements(
        scope: AppleUIPlacementScope = .iPhone,
        entries: [(ConversationHeaderPlacement, UIPlacementVisibility)]
    ) -> AppleShellPlacements {
        let region = ConversationHeaderPlacement.region
        let hosts = scope == .mac ? ["macos"] : ["ios"]
        let baseline = UIPlacementBucket(
            scope: .init("global"),
            regionId: region.id,
            entries: entries.map { UIPlacementEntry(id: $0.0.id, binding: .init(hosts: hosts), visibility: .more) }
        )
        let override = UIPlacementBucket(
            scope: .init(scope.rawValue),
            regionId: region.id,
            entries: entries.map { UIPlacementEntry(id: $0.0.id, visibility: $0.1) }
        )
        let projection = UIPlacementProjection(
            layout: .init(baseline: [baseline], overrides: [override]),
            recommendation: .init(baseline: [baseline]),
            scope: scope,
            region: region
        )
        return AppleShellPlacements(scope: scope, header: projection)
    }

    @MainActor @Test func attachRequestStaysAliveAcrossExpansionDelayAndRejectsStaleOrCancelledTasks() async throws {
        let controller = CompactFloatingController()
        controller.expandAndAttach()
        let first = try #require(controller.pendingAttachRequest)
        #expect(controller.manuallyExpanded)
        #expect(controller.reservesFooterSpace)

        // The pending ID must remain intact throughout the delay so SwiftUI's `.task(id:)` never self-cancels.
        var aliveDuringWait = false
        let openedFirst = await controller.attachAfterExpansion(first) {
            aliveDuringWait = (controller.pendingAttachRequest == first)
        }
        #expect(aliveDuringWait)
        #expect(openedFirst)
        #expect(controller.pendingAttachRequest == nil)
        #expect(await !controller.attachAfterExpansion(first) {})

        // Default 60 ms delay path completes and consumes the request once.
        controller.expandAndAttach()
        let delayed = try #require(controller.pendingAttachRequest)
        #expect(await controller.attachAfterExpansion(delayed))
        #expect(controller.pendingAttachRequest == nil)

        // A second tap supersedes the first request without losing the newer ID.
        controller.expandAndAttach()
        let superseded = try #require(controller.pendingAttachRequest)
        var latestAfterSupersede: UUID?
        let supersededResult = await controller.attachAfterExpansion(superseded) {
            controller.expandAndAttach()
            latestAfterSupersede = controller.pendingAttachRequest
        }
        #expect(!supersededResult)
        let newest = try #require(latestAfterSupersede)
        #expect(newest != superseded)
        #expect(controller.pendingAttachRequest == newest)
        #expect(await controller.attachAfterExpansion(newest) {})
        #expect(controller.pendingAttachRequest == nil)

        // Focus, dictation, and conversation switches invalidate in-flight attach requests.
        controller.expandAndAttach()
        let focusInterrupted = try #require(controller.pendingAttachRequest)
        #expect(await !controller.attachAfterExpansion(focusInterrupted) {
            controller.expandAndFocus()
        })
        #expect(controller.pendingFocusRequest != nil)

        controller.expandAndAttach()
        let dictationInterrupted = try #require(controller.pendingAttachRequest)
        #expect(await !controller.attachAfterExpansion(dictationInterrupted) {
            controller.expandAndDictate()
        })
        #expect(controller.pendingDictationRequest != nil)

        controller.expandAndAttach()
        let switchInterrupted = try #require(controller.pendingAttachRequest)
        #expect(await !controller.attachAfterExpansion(switchInterrupted) {
            controller.resetForConversationSwitch()
        })
        #expect(!controller.manuallyExpanded)

        // Cancelling the task mid-wait never fires the picker.
        controller.expandAndAttach()
        let cancelledID = try #require(controller.pendingAttachRequest)
        let task = Task { @MainActor in
            await controller.attachAfterExpansion(cancelledID) {
                try? await Task.sleep(for: .seconds(5))
            }
        }
        await Task.yield()
        task.cancel()
        #expect(await !task.value)

        // ComposerPickersModifier routes attach through CompactFloatingAttach so it stays isolated from body rebuilds.
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let coordinatorSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ComposerModifiersCoordinator.swift"),
            encoding: .utf8
        )
        #expect(coordinatorSource.contains(".modifier(CompactFloatingAttach("))
    }

    @MainActor @Test func inPlaceConversationSwitchResyncsDraftAndAttachmentProtection() {
        let model = AppModel(readHubRegistry: { .registry(HubRegistry()) })
        let chatA = SessionKey(machineID: "hub", sessionID: "chat-a")
        let chatB = SessionKey(machineID: "hub", sessionID: "chat-b")
        let chatC = SessionKey(machineID: "hub", sessionID: "chat-c")

        model.setDraft("draft A", for: chatA)
        model.setDraft("draft B", for: chatB)

        let controller = CompactFloatingController()
        let initialA = CompactFloatingDraftPresence.read(for: chatA, in: model)
        #expect(initialA == CompactFloatingDraftPresence(hasDraft: true, hasAttachments: false))
        controller.hasDraft = initialA.hasDraft
        controller.hasAttachments = initialA.hasAttachments
        controller.expandAndFocus()

        // Switching from a conversation with a draft to another conversation that ALSO has a draft
        // must keep `hasDraft == true` so the composer does not collapse into the floating pill.
        let presenceB = CompactFloatingDraftPresence.read(for: chatB, in: model)
        #expect(presenceB == CompactFloatingDraftPresence(hasDraft: true, hasAttachments: false))
        controller.resetForConversationSwitch(hasDraft: presenceB.hasDraft, hasAttachments: presenceB.hasAttachments)
        #expect(!controller.manuallyExpanded)
        #expect(controller.hasDraft)
        #expect(!controller.hasAttachments)
        var inputsB = baseInputs()
        inputsB.hasDraft = controller.hasDraft
        inputsB.hasAttachments = controller.hasAttachments
        #expect(!controller.state.isCollapsed(for: inputsB))

        // Switching between two conversations that both carry attachments keeps `hasAttachments == true`.
        let context = ContextRef(kind: "context", title: "Spec", url: "", text: "Pinned note")
        model.setDraft("", for: chatA)
        model.setDraft("", for: chatB)
        model.setComposerContexts([context], for: chatA)
        model.setComposerContexts([context], for: chatB)
        let attachedA = CompactFloatingDraftPresence.read(for: chatA, in: model)
        let attachedB = CompactFloatingDraftPresence.read(for: chatB, in: model)
        #expect(attachedA == CompactFloatingDraftPresence(hasDraft: false, hasAttachments: true))
        #expect(attachedB == CompactFloatingDraftPresence(hasDraft: false, hasAttachments: true))
        controller.resetForConversationSwitch(hasDraft: attachedB.hasDraft, hasAttachments: attachedB.hasAttachments)
        #expect(!controller.hasDraft)
        #expect(controller.hasAttachments)
        var attachedInputs = baseInputs()
        attachedInputs.hasDraft = controller.hasDraft
        attachedInputs.hasAttachments = controller.hasAttachments
        #expect(!controller.state.isCollapsed(for: attachedInputs))

        // Switching to an empty conversation clears both flags and allows collapse.
        let emptyC = CompactFloatingDraftPresence.read(for: chatC, in: model)
        #expect(emptyC == CompactFloatingDraftPresence(hasDraft: false, hasAttachments: false))
        controller.resetForConversationSwitch(hasDraft: emptyC.hasDraft, hasAttachments: emptyC.hasAttachments)
        #expect(!controller.hasDraft)
        #expect(!controller.hasAttachments)
        var emptyInputs = baseInputs()
        emptyInputs.hasDraft = controller.hasDraft
        emptyInputs.hasAttachments = controller.hasAttachments
        #expect(controller.state.isCollapsed(for: emptyInputs))
    }

    @MainActor @Test func compactOverviewAndTerminalShortcutsHonorHeaderVisibilityAndKeepFilesInMoreMenu() throws {
        let defaults = AppleShellPlacements(scope: .iPhone)
        let pinned = headerPlacements(entries: [(.overview, .pinned), (.files, .pinned), (.terminal, .pinned)])
        let more = headerPlacements(entries: [(.overview, .more), (.files, .more), (.terminal, .more)])
        let hidden = headerPlacements(entries: [(.overview, .hidden), (.files, .hidden), (.terminal, .hidden)])

        // Default iPhone placements pin Session Overview (shown when online) and keep Terminal in More.
        #expect(CompactFloatingChromeState.showsCompactOverviewShortcut(connection: .online, placements: defaults))
        #expect(!CompactFloatingChromeState.showsCompactOverviewShortcut(connection: .connecting, placements: defaults))
        #expect(!CompactFloatingChromeState.showsCompactOverviewShortcut(connection: .waitingForNetwork, placements: defaults))
        #expect(!CompactFloatingChromeState.showsCompactTerminalShortcut(isAgentChat: true, canTerminal: true, placements: defaults))

        // Explicit `.pinned` exposes Session Info when online and Terminal when the session has capability.
        #expect(CompactFloatingChromeState.showsCompactOverviewShortcut(connection: .online, placements: pinned))
        #expect(!CompactFloatingChromeState.showsCompactOverviewShortcut(connection: .connecting, placements: pinned))
        #expect(CompactFloatingChromeState.showsCompactTerminalShortcut(isAgentChat: true, canTerminal: true, placements: pinned))
        #expect(!CompactFloatingChromeState.showsCompactTerminalShortcut(isAgentChat: false, canTerminal: true, placements: pinned))
        #expect(!CompactFloatingChromeState.showsCompactTerminalShortcut(isAgentChat: true, canTerminal: false, placements: pinned))

        // Explicit `.more` moves Session Info and Terminal out of direct compact shortcuts into More.
        #expect(!CompactFloatingChromeState.showsCompactOverviewShortcut(connection: .online, placements: more))
        #expect(!CompactFloatingChromeState.showsCompactTerminalShortcut(isAgentChat: true, canTerminal: true, placements: more))

        // Explicit `.hidden` suppresses both direct compact shortcuts and More menu entries.
        #expect(!CompactFloatingChromeState.showsCompactOverviewShortcut(connection: .online, placements: hidden))
        #expect(!CompactFloatingChromeState.showsCompactTerminalShortcut(isAgentChat: true, canTerminal: true, placements: hidden))

        // Tapping Session Info opens SessionOverviewSheet via SessionOverviewUI.openOverview().
        let overviewUI = SessionOverviewUI()
        #expect(!overviewUI.showOverview)
        overviewUI.openOverview()
        #expect(overviewUI.showOverview)

        // Because Files is no longer pinned to the compact Agent top bar / folded rail, workspace Files must remain
        // reachable in `moreMenuItems` (`AgentActionFacts`) whenever `panes.contains(.files)` and not `.hidden`,
        // including when `.files` is configured as `.pinned`, `.more`, or unconfigured default.
        let session = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"agent-1","status":"working","state":"working","cwd":"/repo","can_terminal":true}"#.utf8
        ))
        for placements in [defaults, pinned, more] {
            let facts = AgentActionFacts(
                session: session,
                panes: [.chat, .files, .terminal],
                terminalPlacement: placements.effectiveHeaderVisibility(.terminal),
                headerProjection: placements.header
            )
            #expect(facts.items.contains { $0.id == .files })
            let visibleInMenu = facts.layout.top.contains { $0.id == .files }
                || facts.layout.more.contains { $0.id == .files }
            #expect(visibleInMenu)
        }

        let moreFacts = AgentActionFacts(
            session: session,
            panes: [.chat, .files, .terminal],
            terminalPlacement: more.effectiveHeaderVisibility(.terminal),
            headerProjection: more.header
        )
        #expect(moreFacts.items.contains { $0.id == .terminal })

        let hiddenFacts = AgentActionFacts(
            session: session,
            panes: [.chat, .files, .terminal],
            terminalPlacement: hidden.effectiveHeaderVisibility(.terminal),
            headerProjection: hidden.header
        )
        #expect(!hiddenFacts.items.contains { $0.id == .files })
        #expect(!hiddenFacts.items.contains { $0.id == .terminal })
    }

    @Test func liquidGlassVerticalRailsDoNotStackManualSoftShadow() throws {
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()

        let railFiles = [
            "Persona/Views/Chat/CompactFloatingChrome.swift",
            "Persona/Views/Shell/DuoFoldedCodexDrawer.swift",
            "Persona/Views/Assistant/AssistantSidebar.swift",
            "Persona/Views/Assistant/AssistantSidebarFooter.swift",
            "Persona/DesignSystem/ShellComponents.swift",
        ]
        for path in railFiles {
            let source = try String(contentsOf: appleRoot.appending(path: path), encoding: .utf8)
            #expect(!source.contains("StyleSpec.current.softShadow"), "\(path) must rely on native surface elevation without stacking softShadow")
        }

        // Hairline borders remain intact on glass rail capsules/circles so light mode and non-glass fallbacks stay crisp.
        let compactChromeSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/CompactFloatingChrome.swift"),
            encoding: .utf8
        )
        #expect(compactChromeSource.contains(".overlay(Capsule().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))"))

        let codexDrawerSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Shell/DuoFoldedCodexDrawer.swift"),
            encoding: .utf8
        )
        #expect(codexDrawerSource.contains(".overlay(Circle().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))"))

        // Non-glass Clay / Island SoftButtonStyle retains its softShadow for raised non-glass pills.
        let stylingSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/DesignSystem/Styling.swift"),
            encoding: .utf8
        )
        #expect(stylingSource.contains("private struct SoftButtonStyle"))
        #expect(stylingSource.contains("StyleSpec.current.softShadow"))
    }

    @Test func foldedDuoCompactRailRemovesHardTopBandAndKeepsRailAlignedAt174Pt() throws {
        // Folded iPhone Duo in compact floating vertical-rail mode removes the 24 pt outer top pad on `page`.
        let foldedCompactActive = CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 466
        )
        #expect(foldedCompactActive)
        let compactPageTop = CompactFloatingFoldedRailLayout.pageTopPad(
            sideBars: true,
            ownSafeTop: 0,
            minimum: SplitTopPadState.minimum,
            foldedCompactRail: foldedCompactActive
        )
        #expect(compactPageTop == 0)

        // Because `duoFoldedCodexTopPad` receives `compactPageTop` (0), the closed rail aligns pixel-for-pixel
        // with `DuoFoldedCodexRailOverlay` at `Theme.Shell.systemBarTopOuter` (174 pt).
        let openRailTop = DuoFoldedCodexDrawerLayout.railTopClearance(windowWidth: 466)
        let closedRailLocalOffset = CompactFloatingFoldedRailLayout.topOffset(
            windowWidth: 466,
            containerTopPad: compactPageTop
        )
        #expect(openRailTop == Theme.Shell.systemBarTopOuter)
        #expect(compactPageTop + closedRailLocalOffset == openRailTop)
        #expect(closedRailLocalOffset == 174)

        // Classic non-compact mode on folded Duo keeps the standard 24 pt top pad so its traditional top bar is untouched.
        let foldedClassicActive = CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: false,
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 466
        )
        #expect(!foldedClassicActive)
        let classicPageTop = CompactFloatingFoldedRailLayout.pageTopPad(
            sideBars: true,
            ownSafeTop: 0,
            minimum: SplitTopPadState.minimum,
            foldedCompactRail: foldedClassicActive
        )
        #expect(classicPageTop == SplitTopPadState.minimum)
        #expect(classicPageTop + CompactFloatingFoldedRailLayout.topOffset(windowWidth: 466, containerTopPad: classicPageTop) == openRailTop)

        // Ordinary compact iPhone (no side bars) keeps 0 top pad regardless of compact floating preference.
        let ordinaryPhoneTop = CompactFloatingFoldedRailLayout.pageTopPad(
            sideBars: false,
            ownSafeTop: 59,
            minimum: SplitTopPadState.minimum,
            foldedCompactRail: false
        )
        #expect(ordinaryPhoneTop == 0)

        // Unfolded iPhone Duo landscape (regular width) never activates foldedCompactRail and preserves SplitTopPadState.
        let unfoldedActive = CompactFloatingFoldedRailLayout.isActive(
            preferenceEnabled: true,
            isPhone: true,
            isCompactWidth: false,
            railEdge: .trailing,
            windowWidth: 951
        )
        #expect(!unfoldedActive)
        #expect(CompactFloatingFoldedRailLayout.pageTopPad(
            sideBars: true,
            ownSafeTop: 0,
            minimum: SplitTopPadState.minimum,
            foldedCompactRail: unfoldedActive
        ) == SplitTopPadState.minimum)

        // Verify AssistantDrawerLayout wires pageTop to both `page.padding(.top, pageTop)` and `duoFoldedCodexTopPad`.
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let drawerSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantDrawerLayout.swift"),
            encoding: .utf8
        )
        #expect(drawerSource.contains("CompactFloatingFoldedRailLayout.pageTopPad("))
        #expect(drawerSource.contains(".environment(\\.duoFoldedCodexTopPad, codexOverlay ? pageTop : 0)"))
        #expect(drawerSource.contains("sidebar.padding(.top, sidebarTop)"))
    }
}
