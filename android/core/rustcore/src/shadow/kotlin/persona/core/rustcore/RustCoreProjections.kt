package persona.core.rustcore

/** Only the separate observer jar can reach these debug/test JNI exports from the data layer. */
object RustCoreProjections {
    fun needsYou(input: String): String = NativeBridge.projectNeedsYou(input)
    fun sessionSearch(input: String): String = NativeBridge.projectSessionSearch(input)
    fun inbox(input: String): String = NativeBridge.projectInbox(input)
    fun entries(input: String): String = NativeBridge.projectEntries(input)
    fun triage(input: String): String = NativeBridge.projectTriage(input)
    fun deepLinks(input: String): String = NativeBridge.projectDeepLinks(input)
    fun sideFold(input: String): String = NativeBridge.projectSideFold(input)
    fun cardActions(input: String): String = NativeBridge.projectCardActions(input)
    fun modelNames(input: String): String = NativeBridge.projectModelNames(input)
    fun countsViews(input: String): String = NativeBridge.projectCountsViews(input)
    fun toolNames(input: String): String = NativeBridge.projectToolNames(input)
    fun linkRouting(input: String): String = NativeBridge.projectLinkRouting(input)
    fun permissionTitle(input: String): String = NativeBridge.projectPermissionTitle(input)
    fun navigation(input: String): String = NativeBridge.projectNavigation(input)
    fun usageWindows(input: String): String = NativeBridge.projectUsageWindows(input)
    fun replyLanguage(input: String): String = NativeBridge.projectReplyLanguage(input)
    fun injected(input: String): String = NativeBridge.projectInjected(input)
    fun starPrompt(input: String): String = NativeBridge.projectStarPrompt(input)
    fun agentNames(input: String): String = NativeBridge.projectAgentNames(input)
    fun rewindEdit(input: String): String = NativeBridge.projectRewindEdit(input)
    fun forward(input: String): String = NativeBridge.projectForward(input)
    fun timeRule(input: String): String = NativeBridge.projectTimeRule(input)
}
