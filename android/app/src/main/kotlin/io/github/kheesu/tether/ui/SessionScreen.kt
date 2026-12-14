package io.github.kheesu.tether.ui

import android.content.ContentResolver
import android.net.Uri
import android.provider.OpenableColumns
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.wrapContentHeight
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.ArrowForward
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material.icons.automirrored.outlined.List
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.ArrowDropDown
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material.icons.filled.Edit
import androidx.compose.material.icons.filled.KeyboardArrowDown
import androidx.compose.material.icons.filled.Menu
import androidx.compose.material.icons.filled.MoreVert
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.outlined.Description
import androidx.compose.material.icons.outlined.HideImage
import androidx.compose.material.icons.outlined.Language
import androidx.compose.material.icons.outlined.MyLocation
import androidx.compose.material.icons.outlined.PushPin
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.VerticalDivider
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import com.connectrpc.getOrThrow
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.consumeEach
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import tether.hub.v1.NodeState
import tether.hub.v1.handoffSessionRequest
import tether.node.v1.Agent
import tether.node.v1.AgentMode
import tether.node.v1.AgentOption
import tether.node.v1.ContextUsage
import tether.node.v1.DiscussionMode
import tether.node.v1.DiscussionParticipant
import tether.node.v1.Item
import tether.node.v1.ListeningPort
import tether.node.v1.ModeLevel
import tether.node.v1.QueuedMessage
import tether.node.v1.SendMode
import tether.node.v1.Session
import tether.node.v1.SessionState
import tether.node.v1.Skill
import tether.node.v1.SlashCommand
import tether.node.v1.TaskState
import tether.node.v1.ToolCall
import tether.node.v1.ToolStatus
import tether.node.v1.Workspace
import tether.node.v1.answerPromptRequest
import tether.node.v1.deleteQueuedMessageRequest
import tether.node.v1.deleteSessionRequest
import tether.node.v1.forkSessionRequest
import tether.node.v1.interruptRequest
import tether.node.v1.knowledgePins
import tether.node.v1.listSkillsRequest
import tether.node.v1.questionAnswer
import tether.node.v1.regenerateSessionTitleRequest
import tether.node.v1.sendMessageRequest
import tether.node.v1.updateQueuedMessageRequest
import tether.node.v1.updateSessionRequest
import tether.node.v1.setClaudeRemoteControlRequest
import tether.node.v1.watchPortsRequest
import io.github.kheesu.tether.net.Hub
import io.github.kheesu.tether.net.UploadedAttachment
import io.github.kheesu.tether.state.AppState
import io.github.kheesu.tether.state.ResolvedPin
import io.github.kheesu.tether.state.Store
import io.github.kheesu.tether.state.Stream
import io.github.kheesu.tether.state.WebAnnotation
import io.github.kheesu.tether.state.elapsedTurnSeconds
import io.github.kheesu.tether.state.formatLiveDuration
import io.github.kheesu.tether.state.formatWebAnnotationsForPrompt
import io.github.kheesu.tether.state.resolveLivePins
import io.github.kheesu.tether.state.sessionTasks
import io.github.kheesu.tether.state.timelineKey
import io.github.kheesu.tether.state.workspaceKey
import java.io.ByteArrayOutputStream
import java.io.IOException
import kotlin.math.roundToInt
import io.github.kheesu.tether.tr

/** One slash command or discovered cross-agent SKILL.md entry for the Composer `/` menu. */
data class SlashMenuItem(
    val name: String,
    val description: String = "",
    val argumentHint: String = "",
)

/** Extracts the active `/prefix` query when the draft starts with `/` and has no whitespace yet. */
internal fun slashQueryOf(text: String): String? {
    if (!text.startsWith("/")) return null
    if (text.any { it.isWhitespace() }) return null
    return text.substring(1)
}

internal fun mergeSlashMenuItems(
    sessionCommands: List<SlashCommand>,
    agentCommands: List<SlashCommand>,
    skills: List<Skill>,
): List<SlashMenuItem> {
    val seen = HashSet<String>()
    val out = ArrayList<SlashMenuItem>()
    fun addCmd(c: SlashCommand) {
        if (seen.add(c.name.lowercase())) {
            out += SlashMenuItem(c.name, c.description, c.argumentHint)
        }
    }
    sessionCommands.forEach(::addCmd)
    agentCommands.forEach(::addCmd)
    for (sk in skills) {
        if (seen.add(sk.name.lowercase())) {
            val tag = if (sk.source == "workspace") tr("[Workspace skill]") else tr("[Global skill]")
            val desc = if (sk.description.isNotBlank()) "$tag ${sk.description}" else tag
            out += SlashMenuItem(sk.name, desc, sk.argumentHint)
        }
    }
    return out
}

@Composable
private fun modeLevelColor(level: ModeLevel?): Color = when (level) {
    ModeLevel.MODE_LEVEL_ASK -> LocalExtra.current.warning
    ModeLevel.MODE_LEVEL_FULL_ACCESS -> MaterialTheme.colorScheme.error
    else -> MaterialTheme.colorScheme.onSurface
}

private fun currentModelTitle(agent: Agent?, session: Session): String {
    val active = session.model.ifBlank { agent?.defaultModel.orEmpty() }
    val matched = agent?.modelsList?.firstOrNull { it.id == active }?.title
    return matched?.takeIf { it.isNotBlank() }
        ?: compactModelLabel(session.resolvedModel.ifBlank { active }).ifBlank { tr("Default model") }
}

private fun currentModeObj(agent: Agent?, session: Session): AgentMode? {
    val active = session.mode.ifBlank { agent?.defaultMode.orEmpty() }
    return agent?.modesList?.firstOrNull { it.id == active }
}

private fun activeAgentOptions(agent: Agent?, session: Session): List<AgentOption> {
    if (agent == null) return emptyList()
    val modelId = session.model.ifBlank { agent.defaultModel }
    val modelObj = agent.modelsList.firstOrNull { it.id == modelId }
    val seen = HashSet<String>()
    val out = ArrayList<AgentOption>()
    for (o in modelObj?.optionsList.orEmpty()) if (seen.add(o.id)) out += o
    for (o in agent.optionsList) if (seen.add(o.id)) out += o
    return out
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SessionScreen(store: Store, hub: Hub, state: AppState, nodeId: String, sessionName: String, nav: Nav) {
    val node = state.nodes[nodeId]
    val session = node?.sessions?.get(sessionName)
    val timeline = state.timelines[timelineKey(nodeId, sessionName)]
    val live = state.stream == Stream.LIVE
    val attempt = rememberAttempt()
    val scope = rememberCoroutineScope()
    val extra = LocalExtra.current

    // Loads the timeline while it is missing: on opening, once the stream is live, and after each
    // hello of the node, which may come back from being away with the timeline still unloaded.
    LaunchedEffect(live, nodeId, sessionName, node != null, node?.hellos) {
        if (live && node != null && timeline == null) attempt(tr("Couldn't open the session")) { store.loadTimeline(nodeId, sessionName) }
    }
    DisposableEffect(nodeId, sessionName) { onDispose { store.closeTimeline(nodeId, sessionName) } }

    if (node == null || session == null) {
        Box(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.background), contentAlignment = Alignment.Center) {
            if (live) Muted(tr("Session not found")) else CircularProgressIndicator(Modifier.size(24.dp))
        }
        return
    }
    val api = hub.node(nodeId).sessions
    val seenStore = LocalSeenStore.current
    LaunchedEffect(nodeId, session.name, session.rev) {
        seenStore?.markSeen(nodeId, session.name, session.rev)
    }
    val wsKnowledge = state.knowledge[workspaceKey(nodeId, session.workspace)]
    LaunchedEffect(live, nodeId, session.workspace, node.hellos) {
        if (live && wsKnowledge?.loaded != true) {
            store.refreshKnowledge(nodeId, session.workspace)
        }
    }
    val livePins = remember(session.knowledgePinsList, wsKnowledge) {
        resolveLivePins(session.knowledgePinsList, wsKnowledge)
    }
    val agent = node.agents.firstOrNull { it.id == session.agent }
    val workspace = node.workspaces[session.workspace]
    val running = session.state == SessionState.SESSION_STATE_RUNNING
    val isClaude = isClaudeAgent(session.agent)
    val isDiscussion = isDiscussionSession(session)
    val isCloud = session.codexCloudThreadId.isNotBlank()
    val uriHandler = LocalUriHandler.current
    val tasks = remember(node.tasks, session.name) { sessionTasks(node.tasks, session.name) }
    val tasksByToolItem = remember(tasks) {
        buildMap {
            for (t in tasks) {
                if (t.toolItem.isNotEmpty() && t.toolItem !in this) put(t.toolItem, t)
            }
        }
    }
    val childrenByParent = remember(timeline?.items) {
        timeline?.items.orEmpty()
            .filter { it.parentToolId.isNotEmpty() }
            .groupBy { it.parentToolId }
    }

    var drawerOpen by remember { mutableStateOf(false) }
    var sheetPage by remember { mutableStateOf<String?>(null) }
    var showThinking by rememberSaveable { mutableStateOf(true) }
    var confirmDelete by remember { mutableStateOf(false) }
    var showHandoff by remember { mutableStateOf(false) }
    var showPreviewPicker by remember { mutableStateOf(false) }
    var inspectingTool by remember { mutableStateOf<ToolCall?>(null) }
    var skills by remember(nodeId, session.workspace) { mutableStateOf<List<Skill>>(emptyList()) }

    // Clawd animation state: tracks composer focus/typing warm-up, idle nap time & active turn elapsed time
    var composing by remember(nodeId, sessionName) { mutableStateOf(false) }
    var lastTouchedMs by remember(nodeId, sessionName) { mutableLongStateOf(System.currentTimeMillis()) }
    var warmUpAtMs by remember(nodeId, sessionName) { mutableLongStateOf(0L) }
    var runStartMs by remember(nodeId, sessionName) { mutableLongStateOf(if (running) System.currentTimeMillis() else 0L) }
    var nowMs by remember { mutableLongStateOf(System.currentTimeMillis()) }

    LaunchedEffect(running) {
        if (running) {
            if (runStartMs == 0L) runStartMs = System.currentTimeMillis()
            lastTouchedMs = System.currentTimeMillis()
        } else {
            runStartMs = 0L
            lastTouchedMs = System.currentTimeMillis()
        }
    }
    LaunchedEffect(running, session.attention, composing, isClaude) {
        // Lightweight 1s heartbeat for elapsed timer and Clawd's warm-up -> stand -> snooze transitions.
        while (true) {
            delay(1_000L)
            nowMs = System.currentTimeMillis()
        }
    }

    LaunchedEffect(nodeId, session.workspace) {
        skills = runCatching {
            api.listSkills(listSkillsRequest { this.workspace = session.workspace }).getOrThrow().skillsList
        }.getOrDefault(emptyList())
    }

    val slashMenuItems = remember(timeline?.commands, agent?.commandsList, skills) {
        mergeSlashMenuItems(timeline?.commands.orEmpty(), agent?.commandsList.orEmpty(), skills)
    }

    val snackbar = LocalSnackbar.current
    val replaceSession: (String, String) -> Unit = { targetNode, targetSession ->
        if (targetNode != nodeId || targetSession != session.name) {
            nav.replace(Route.Session(targetNode, targetSession))
        }
    }
    val pushSession: (String, String) -> Unit = { targetNode, targetSession ->
        if (targetNode != nodeId || targetSession != session.name) {
            nav.push(Route.Session(targetNode, targetSession))
        }
    }

    val webAnnotations = state.webAnnotations[timelineKey(nodeId, sessionName)].orEmpty()

    suspend fun sendWithMode(
        text: String,
        attachments: List<String>,
        mode: SendMode,
        includeAnnotations: Boolean = false,
    ): Boolean = try {
        val pending = if (includeAnnotations) webAnnotations else emptyList()
        val formatted = formatWebAnnotationsForPrompt(pending, text)
        val finalAttachments = attachments + formatted.attachments.map { it.id }
        api.sendMessage(sendMessageRequest {
            this.session = session.name
            this.text = formatted.text
            this.attachments += finalAttachments
            this.mode = mode
        }).getOrThrow()
        if (pending.isNotEmpty()) {
            store.clearWebAnnotations(nodeId, session.name, pending.map { it.id }.toSet())
        }
        lastTouchedMs = System.currentTimeMillis()
        true
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        snackbar.showSnackbar(tr("Send failed: {0}", reason(e)))
        false
    }

    val openPreview: (Int, String) -> Unit = { port, title ->
        nav.push(Route.Preview(nodeId = nodeId, sessionName = session.name, port = port, title = title))
    }

    val openWorkspaceTools: (WorkspaceToolTab, String?) -> Unit = { tab, initialPath ->
        nav.push(
            Route.WorkspaceTools(
                nodeId = nodeId,
                workspace = session.workspace,
                workspaceTitle = workspace?.title?.ifBlank { session.workspace } ?: session.workspace,
                initialTab = tab,
                initialFilePath = initialPath,
            ),
        )
    }

    val openKnowledge: (KnowledgeTab, String?) -> Unit = { tab, itemName ->
        nav.push(
            Route.Knowledge(
                nodeId = nodeId,
                workspace = session.workspace,
                workspaceTitle = workspace?.title?.ifBlank { session.workspace } ?: session.workspace,
                sessionName = session.name,
                initialTab = tab,
                initialItemName = itemName,
            ),
        )
    }

    val headerSub = buildList {
        if (isDiscussion && session.hasDiscussion()) {
            add(tr("{0} · {1} people", session.discussion.modeSnapshot.title, session.discussion.participantsCount))
        } else if (isCloud) {
            add(tr("Codex Cloud"))
        } else {
            add(agentShortName(session.agent, agent?.title.orEmpty()))
        }
        val loc = listOf(node.node.title, workspace?.title.orEmpty()).filter { it.isNotBlank() }.joinToString("/")
        if (loc.isNotBlank()) add(loc)
        if (session.hasContext() && session.context.windowTokens > 0 && session.context.usedTokens > 0) {
            val pct = ((session.context.usedTokens * 100) / session.context.windowTokens).coerceIn(0, 100)
            add("${pct}%")
        }
        session.worktreeBranch.takeIf { it.isNotBlank() }?.let { add("⎇ $it") }
    }.joinToString(" · ")

    val runningTaskCount = remember(tasks, isDiscussion, session, node.sessions, timeline?.items) {
        val base = tasks.count { it.state == TaskState.TASK_STATE_RUNNING }
        if (!isDiscussion || !session.hasDiscussion()) {
            base
        } else {
            val latestProgress = timeline?.items?.lastOrNull { it.bodyCase == Item.BodyCase.DISCUSSION_PROGRESS }?.discussionProgress
            val activeParticipants = session.discussion.participantsList.count { p ->
                val child = if (p.session.isNotBlank()) node.sessions[p.session] else null
                val progressState = latestProgress?.participantsList?.firstOrNull { it.participantId == p.id }?.state.orEmpty()
                child?.state == SessionState.SESSION_STATE_RUNNING ||
                    child?.attention == true ||
                    progressState == "running" ||
                    progressState == "needs_input"
            }
            base + activeParticipants
        }
    }
    val timelineListState = rememberLazyListState()
    val timelineEntries = remember(timeline?.items) { timeline?.items?.let(::groupTimelineEntries) }
    val answerPromptAction: (Item, tether.node.v1.PromptOption, List<List<String>>, String) -> Unit = { prompt, option, answers, feedback ->
        attempt(tr("Couldn't respond")) {
            api.answerPrompt(answerPromptRequest {
                this.session = session.name
                this.item = prompt.id
                this.option = option.id
                this.answers += answers.map { questionAnswer { answer += it } }
                if (feedback.isNotBlank()) this.text = feedback
            }).getOrThrow()
        }
    }
    val locateInTimeline: (String) -> Unit = { targetId ->
        val entries = timelineEntries.orEmpty()
        val idx = entries.indexOfFirst { entry ->
            when (entry) {
                is TimelineEntry.Single -> entry.item.id == targetId
                is TimelineEntry.Tools -> entry.items.any { it.id == targetId }
            }
        }
        if (idx >= 0) {
            val earlier = timeline?.earlier ?: 0
            val leading = 1 + (if (session.hasHandoff()) 1 else 0) + (if (earlier > 0) 1 else 0)
            scope.launch { timelineListState.animateScrollToItem(leading + idx) }
        }
    }

    BoxWithConstraints(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.background)) {
        val isWide = maxWidth >= 840.dp
        var panelOpen by rememberSaveable(nodeId, sessionName, isWide) { mutableStateOf(isWide) }
        var panelPage by remember(nodeId, sessionName) { mutableStateOf<SidePanelPage>(SidePanelPage.Overview) }
        val openSubagentDetail: (Item) -> Unit = { subItem ->
            drawerOpen = false
            panelPage = SidePanelPage.Detail(
                taskName = tasksByToolItem[subItem.id]?.name,
                toolItemId = subItem.id,
            )
            panelOpen = true
        }
        val activeCommands = remember(timeline?.commands, agent?.commandsList) {
            val told = timeline?.commands.orEmpty()
            told.ifEmpty { agent?.commandsList.orEmpty() }
        }

        Row(Modifier.fillMaxSize()) {
            Column(Modifier.weight(1f).fillMaxHeight().imePadding()) {
                // Main transcript box with ccd-android floating pill header overlaid on top
                Box(Modifier.weight(1f).fillMaxWidth()) {
                    val items = timeline?.items
                    val entries = timelineEntries
                    if (items == null || entries == null) {
                        Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                            Column(horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(10.dp)) {
                                if (isClaude) Clawd("walk", ClawdSize.Inline)
                                else AgentBrandIcon(session.agent, 28.dp)
                                Muted(tr("Loading the session…"))
                            }
                        }
                    } else {
                        val atBottom = !timelineListState.canScrollForward
                        // Earlier turns load above what is shown: the entry that was the
                        // first stays where it is.
                        val earlier = timeline.earlier
                        val leading = 1 + (if (session.hasHandoff()) 1 else 0) + (if (earlier > 0) 1 else 0)
                        var firstShown by remember { mutableStateOf<String?>(null) }
                        LaunchedEffect(earlier) {
                            val index = entries.indexOfFirst { it.key == firstShown }
                            firstShown = null
                            if (index > 0) timelineListState.scrollToItem(leading + index)
                        }
                        LaunchedEffect(entries.size, items.lastOrNull()) {
                            if (atBottom && entries.isNotEmpty()) timelineListState.scrollToItem(leading + entries.lastIndex, Int.MAX_VALUE)
                        }
                        LazyColumn(
                            Modifier.fillMaxSize(),
                            state = timelineListState,
                            contentPadding = PaddingValues(
                                start = 16.dp,
                                end = 16.dp,
                                top = 104.dp,
                                bottom = 14.dp,
                            ),
                            verticalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            item(key = "quick-strip") {
                                Row(
                                    Modifier.fillMaxWidth().padding(bottom = 2.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    if (!isCloud) {
                                    PillChip(
                                        label = "Diff",
                                        onClick = { openWorkspaceTools(WorkspaceToolTab.DIFF, null) },
                                        containerColor = extra.raised,
                                        borderColor = extra.ring,
                                    )
                                    PillChip(
                                        label = tr("Files"),
                                        onClick = { openWorkspaceTools(WorkspaceToolTab.FILES, null) },
                                        containerColor = extra.raised,
                                        borderColor = extra.ring,
                                    )
                                    PillChip(
                                        label = tr("Preview"),
                                        onClick = { showPreviewPicker = true },
                                        containerColor = extra.raised,
                                        borderColor = extra.ring,
                                    )
                                    }
                                    Box(Modifier.weight(1f)) {
                                        QuickSessionStrip(state, nodeId, session, replaceSession)
                                    }
                                }
                                val remote = session.claudeRemoteControl
                                if (remote.enabled || remote.pending || remote.error.isNotBlank()) {
                                    Row(verticalAlignment = Alignment.CenterVertically) {
                                        Muted(when {
                                            remote.pending -> tr("Updating Claude Remote Control…")
                                            remote.error.isNotBlank() -> remote.error
                                            else -> tr("Claude Remote Control is on")
                                        }, Modifier.weight(1f))
                                        if (remote.sessionUrl.isNotBlank()) {
                                            TextButton(onClick = { uriHandler.openUri(remote.sessionUrl) }) { Text(tr("Open in Claude")) }
                                        }
                                    }
                                }
                                if (session.codexCloudWaiting) Muted(tr("Respond to the pending request in the Codex app"))
                                if (session.codexCloudError.isNotBlank()) Muted(session.codexCloudError)
                            }
                            if (session.hasHandoff()) {
                                item(key = "handoff-banner") {
                                    HandoffBannerCard(nodeId, session.handoff, pushSession)
                                }
                            }
                            if (earlier > 0) {
                                item(key = "earlier-turns") {
                                    Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
                                        PillChip(
                                            label = tr("Show {0} earlier turns", earlier),
                                            onClick = {
                                                firstShown = entries.firstOrNull()?.key
                                                attempt(tr("Couldn't load earlier chats")) { store.loadTimeline(nodeId, sessionName, all = true) }
                                            },
                                            containerColor = extra.raised,
                                            borderColor = extra.ring,
                                        )
                                    }
                                }
                            }
                            items(entries, key = { it.key }) { entry ->
                                when (entry) {
                                    is TimelineEntry.Tools -> ToolGroupCard(
                                        tools = entry.items.map { it.tool },
                                        onInspect = { inspectingTool = it },
                                    )
                                    is TimelineEntry.Single -> TimelineItem(
                                        hub = hub,
                                        nodeId = nodeId,
                                        item = entry.item,
                                        workspace = session.workspace,
                                        showThinking = showThinking,
                                        tasksByToolItem = tasksByToolItem,
                                        childrenByParent = childrenByParent,
                                        discussionMode = if (isDiscussion && session.hasDiscussion()) session.discussion.modeSnapshot else null,
                                        onOpenSession = pushSession,
                                        onJumpToItem = locateInTimeline,
                                        onInspectTool = { inspectingTool = it },
                                        onOpenSubagent = openSubagentDetail,
                                        answer = answerPromptAction,
                                    )
                                }
                            }
                        }
                        if (!atBottom && entries.isNotEmpty()) {
                            Row(
                                Modifier
                                    .align(Alignment.BottomCenter)
                                    .padding(bottom = 10.dp)
                                    .raisedSurface(CircleShape, lift = 6.dp)
                                    .clickable { scope.launch { timelineListState.animateScrollToItem(leading + entries.lastIndex) } }
                                    .padding(horizontal = 13.dp, vertical = 7.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                Icon(Icons.Filled.KeyboardArrowDown, contentDescription = null, modifier = Modifier.size(16.dp))
                                Text(tr("Back to the bottom"), style = MaterialTheme.typography.labelMedium)
                            }
                        }
                    }

                    // Soft vertical fade under the floating pill header
                    val pageBg = MaterialTheme.colorScheme.background
                    Box(
                        Modifier
                            .align(Alignment.TopCenter)
                            .fillMaxWidth()
                            .height(104.dp)
                            .background(
                                Brush.verticalGradient(
                                    0f to pageBg,
                                    0.68f to pageBg.copy(alpha = 0.92f),
                                    1f to pageBg.copy(alpha = 0f),
                                ),
                            ),
                    )

                    // ccd-android style floating pill header: [Drawer ☰] [Agent Icon + Title + Meta Pill] [Tasks ≡] [Menu ⋯]
                    Row(
                        Modifier
                            .align(Alignment.TopCenter)
                            .fillMaxWidth()
                            .statusBarsPadding()
                            .padding(horizontal = 12.dp, vertical = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        RoundIconBtn(
                            icon = Icons.Filled.Menu,
                            contentDescription = tr("Open session list"),
                            onClick = {
                                if (!isWide) panelOpen = false
                                drawerOpen = true
                            },
                            size = 42.dp,
                            iconSize = 20.dp,
                        )
                        Row(
                            Modifier
                                .weight(1f)
                                .height(48.dp)
                                .raisedSurface(CircleShape, lift = 8.dp)
                                .clickable(plainInteraction(), null) { sheetPage = "menu" }
                                .padding(horizontal = 14.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            AgentBrandIcon(agent = session.agent, size = 20.dp)
                            Column(Modifier.weight(1f)) {
                                Row(
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    if (session.titleGenerating) {
                                        CircularProgressIndicator(
                                            modifier = Modifier.size(12.dp),
                                            strokeWidth = 1.6.dp,
                                            color = MaterialTheme.colorScheme.primary,
                                        )
                                    }
                                    Text(
                                        text = session.title.ifBlank { tr("Untitled session") },
                                        modifier = Modifier.weight(1f, fill = false),
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                        style = MaterialTheme.typography.titleSmall,
                                        color = MaterialTheme.colorScheme.onSurface.copy(
                                            alpha = if (session.titleGenerating) 0.72f else 1f,
                                        ),
                                    )
                                }
                                Text(
                                    text = if (session.titleGenerating) tr("Auto-generating a title…") else headerSub,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                            if (session.plan) {
                                Text(
                                    "Plan",
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.primary,
                                    modifier = Modifier
                                        .clip(CircleShape)
                                        .background(MaterialTheme.colorScheme.primaryContainer)
                                        .padding(horizontal = 6.dp, vertical = 2.dp),
                                )
                            }
                        }
                        Box {
                            RoundIconBtn(
                                icon = Icons.AutoMirrored.Outlined.List,
                                contentDescription = tr("Environment and tasks panel"),
                                onClick = {
                                    drawerOpen = false
                                    if (panelOpen && panelPage is SidePanelPage.Overview) {
                                        panelOpen = false
                                    } else {
                                        panelPage = SidePanelPage.Overview
                                        panelOpen = true
                                    }
                                },
                                size = 42.dp,
                                iconSize = 20.dp,
                                tint = if (panelOpen) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurface,
                            )
                            if (runningTaskCount > 0) {
                                Box(
                                    Modifier
                                        .align(Alignment.TopEnd)
                                        .clip(CircleShape)
                                        .background(MaterialTheme.colorScheme.primary)
                                        .padding(horizontal = 5.dp, vertical = 1.dp),
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        if (runningTaskCount > 9) "9+" else runningTaskCount.toString(),
                                        style = MaterialTheme.typography.labelSmall,
                                        color = MaterialTheme.colorScheme.onPrimary,
                                    )
                                }
                            }
                        }
                        RoundIconBtn(
                            icon = Icons.Filled.MoreVert,
                            contentDescription = tr("Session menu"),
                            onClick = { sheetPage = "menu" },
                            size = 42.dp,
                            iconSize = 20.dp,
                        )
                    }
                }

            if (session.state == SessionState.SESSION_STATE_FAILED && session.error.isNotBlank()) {
                Text(
                    session.error,
                    Modifier.padding(horizontal = 16.dp, vertical = 4.dp),
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodySmall,
                )
            }

            if (session.state == SessionState.SESSION_STATE_FAILED && session.hasUsageLimit()) {
                UsageLimitLine(session.usageLimit)
            }

            if (session.queuedMessagesCount > 0) {
                QueuedMessagesStrip(
                    queued = session.queuedMessagesList,
                    onSteer = { q ->
                        attempt(tr("Couldn't interject")) {
                            val res = api.updateQueuedMessage(updateQueuedMessageRequest {
                                this.session = session.name
                                this.id = q.id
                                this.mode = SendMode.SEND_MODE_STEER
                            }).getOrThrow()
                            if (res.hasSession()) store.putSession(nodeId, res.session)
                        }
                    },
                    onDelete = { q ->
                        attempt(tr("Couldn't remove the queued message")) {
                            val res = api.deleteQueuedMessage(deleteQueuedMessageRequest {
                                this.session = session.name
                                this.id = q.id
                            }).getOrThrow()
                            if (res.hasSession()) store.putSession(nodeId, res.session)
                        }
                    },
                )
            }

            // Clawd animated crab strip (for Claude) or Brand working strip (for Antigravity / Codex / Gemini / etc.)
            val warming = composing && warmUpAtMs > 0L && (nowMs - warmUpAtMs) < CLAWD_WARM_UP_MS
            val idleMs = (nowMs - lastTouchedMs).coerceAtLeast(0L)
            val elapsedSec = if (running) {
                (if (session.hasTurnStartTime()) elapsedTurnSeconds(session.turnStartTime, nowMs) else null)
                    ?: if (runStartMs > 0L) ((nowMs - runStartMs) / 1000L).coerceAtLeast(0L) else 0L
            } else {
                0L
            }
            AgentActivityStrip(
                session = session,
                agent = agent,
                items = timeline?.items.orEmpty(),
                online = live,
                running = running,
                warming = warming,
                idleMs = idleMs,
                elapsedSec = elapsedSec,
            )

            val hasCustomAccent = LocalAppearanceConfig.current.customAccentHex != null
            val hasDiscussionEntries = remember(timeline?.items) {
                timeline?.items?.any { it.bodyCase == Item.BodyCase.DISCUSSION } == true
            }
            if (webAnnotations.isNotEmpty()) {
                WebAnnotationDock(
                    annotations = webAnnotations,
                    onRemove = { id -> store.removeWebAnnotation(nodeId, session.name, id) },
                    onRemoveScreenshot = { id -> store.dropWebAnnotationScreenshot(nodeId, session.name, id) },
                    onClear = { store.clearWebAnnotations(nodeId, session.name) },
                )
            }
            if (livePins.isNotEmpty()) {
                PinnedKnowledgeDock(
                    pins = livePins,
                    onOpen = { pin -> openKnowledge(if (pin.isPlan) KnowledgeTab.PLANS else KnowledgeTab.NOTES, pin.name) },
                    onUnpin = { target ->
                        val next = livePins.map { it.name }.filterNot { it == target.name }
                        attempt(tr("Couldn't unpin")) {
                            api.updateSession(updateSessionRequest {
                                name = session.name
                                knowledgePins = knowledgePins { names += next }
                            }).getOrThrow()
                        }
                    },
                )
            }

            RemoteHostBanner(workspace)

            Composer(
                placeholder = when {
                    isDiscussion && running -> tr("Interjections apply to the next round · long-press to inject now · @ participants")
                    isDiscussion -> tr("Speak to the room (@ participants · /summarize to summarize now)")
                    running -> tr("Sending queues · long-press send to interject now")
                    else -> tr("Type / for commands or Skills…")
                },
                running = running,
                accentColor = if ((isClaude || isDiscussion) && !hasCustomAccent) extra.clayEmphasized else MaterialTheme.colorScheme.primary,
                allowQueueWhileRunning = true,
                extraHasContent = webAnnotations.isNotEmpty(),
                commands = slashMenuItems,
                mentionParticipants = if (isDiscussion && session.hasDiscussion()) session.discussion.participantsList else emptyList(),
                discussionMode = if (isDiscussion && session.hasDiscussion()) session.discussion.modeSnapshot else null,
                hub = hub,
                nodeId = nodeId,
                onTypingActivity = { focused, typed ->
                    val t = System.currentTimeMillis()
                    if (focused && !composing) {
                        composing = true
                        warmUpAtMs = t
                        lastTouchedMs = t
                    } else if (!focused) {
                        composing = false
                        lastTouchedMs = t
                    }
                    if (typed) {
                        if (t - lastTouchedMs >= CLAWD_NAP_AFTER_MS) warmUpAtMs = t
                        lastTouchedMs = t
                    }
                },
                onSend = { text, attachments ->
                    sendWithMode(
                        text,
                        attachments,
                        if (running) SendMode.SEND_MODE_QUEUE else SendMode.SEND_MODE_UNSPECIFIED,
                        includeAnnotations = true,
                    )
                },
                onSteer = { text, attachments ->
                    sendWithMode(text, attachments, SendMode.SEND_MODE_STEER, includeAnnotations = true)
                },
                onStop = { attempt(tr("Couldn't interrupt")) { api.interrupt(interruptRequest { this.session = session.name }).getOrThrow() } },
            ) {
                if (isDiscussion && session.hasDiscussion()) {
                    PillChip(
                        label = tr("{0} · {1} people", session.discussion.modeSnapshot.title, session.discussion.participantsCount),
                        onClick = {
                            drawerOpen = false
                            panelPage = SidePanelPage.Overview
                            panelOpen = true
                        },
                        containerColor = extra.chip,
                        borderColor = extra.rule,
                    )
                    if (running || hasDiscussionEntries) {
                        PillChip(
                            label = tr("Summarize now"),
                            onClick = {
                                scope.launch {
                                    sendWithMode(
                                        "/summarize",
                                        emptyList(),
                                        if (running) SendMode.SEND_MODE_STEER else SendMode.SEND_MODE_UNSPECIFIED,
                                    )
                                }
                            },
                            textColor = extra.clayEmphasized,
                            containerColor = extra.clay.copy(alpha = 0.14f),
                            borderColor = extra.clay.copy(alpha = 0.35f),
                        )
                    }
                } else if (!isCloud && agent != null) {
                    if (agent.modelsCount > 0) {
                        PillChip(
                            label = currentModelTitle(agent, session),
                            onClick = { sheetPage = "model" },
                            modifier = Modifier.widthIn(max = 160.dp),
                        )
                    }
                    if (agent.modesCount > 0) {
                        val modeObj = currentModeObj(agent, session)
                        PillChip(
                            label = modeObj?.title ?: session.mode.ifBlank { tr("Default mode") },
                            onClick = { sheetPage = "mode" },
                            textColor = modeLevelColor(modeObj?.level),
                        )
                    }
                    if (agent.supportsPlan && session.plan) {
                        PillChip(
                            label = "Plan",
                            onClick = { sheetPage = "menu" },
                            textColor = MaterialTheme.colorScheme.primary,
                            containerColor = MaterialTheme.colorScheme.primaryContainer,
                            borderColor = Color.Transparent,
                        )
                    }
                }
            }
            } // end chat Column

            if (isWide && panelOpen) {
                BackHandler(enabled = panelPage is SidePanelPage.Detail) {
                    panelPage = SidePanelPage.Overview
                }
                VerticalDivider(color = MaterialTheme.colorScheme.outlineVariant)
                Box(
                    Modifier
                        .width(360.dp)
                        .fillMaxHeight()
                        .statusBarsPadding()
                        .navigationBarsPadding(),
                ) {
                    SessionSidePanelContent(
                        page = panelPage,
                        hub = hub,
                        nodeId = nodeId,
                        node = node,
                        session = session,
                        workspace = workspace,
                        tasks = tasks,
                        timelineItems = timeline?.items.orEmpty(),
                        tasksByToolItem = tasksByToolItem,
                        childrenByParent = childrenByParent,
                        commands = activeCommands,
                        showThinking = showThinking,
                        onNavigate = { panelPage = it },
                        onClose = { panelOpen = false },
                        onOpenFiles = { path -> openWorkspaceTools(WorkspaceToolTab.FILES, path) },
                        onOpenDiff = { openWorkspaceTools(WorkspaceToolTab.DIFF, null) },
                        onOpenPreview = openPreview,
                        onSendCompact = {
                            scope.launch {
                                sendWithMode("/compact", emptyList(), if (running) SendMode.SEND_MODE_QUEUE else SendMode.SEND_MODE_UNSPECIFIED)
                            }
                        },
                        onInspectTool = { inspectingTool = it },
                        onOpenSession = pushSession,
                        onAnswerPrompt = answerPromptAction,
                        onLocateInTimeline = locateInTimeline,
                    )
                }
            }
        } // end Row

        // Slide-out left session switcher drawer (ccd-android style)
        SessionDrawer(
            open = drawerOpen,
            state = state,
            currentNodeId = nodeId,
            currentSessionName = session.name,
            onDismiss = { drawerOpen = false },
            onOpenSession = replaceSession,
            onNewSession = { nid, ws -> nav.push(Route.NewSession(nid, ws)) },
            onGoHome = { nav.popToHome() },
            onOpenUsage = { nav.push(Route.Usage()) },
        )

        if (!isWide) {
            SessionSidePanelOverlay(
                open = panelOpen,
                page = panelPage,
                hub = hub,
                nodeId = nodeId,
                node = node,
                session = session,
                workspace = workspace,
                tasks = tasks,
                timelineItems = timeline?.items.orEmpty(),
                tasksByToolItem = tasksByToolItem,
                childrenByParent = childrenByParent,
                commands = activeCommands,
                showThinking = showThinking,
                onNavigate = { panelPage = it },
                onDismiss = { panelOpen = false },
                onOpenFiles = { path -> openWorkspaceTools(WorkspaceToolTab.FILES, path) },
                onOpenDiff = { openWorkspaceTools(WorkspaceToolTab.DIFF, null) },
                onOpenPreview = openPreview,
                onSendCompact = {
                    scope.launch {
                        sendWithMode("/compact", emptyList(), if (running) SendMode.SEND_MODE_QUEUE else SendMode.SEND_MODE_UNSPECIFIED)
                    }
                },
                onInspectTool = { inspectingTool = it },
                onOpenSession = pushSession,
                onAnswerPrompt = answerPromptAction,
                onLocateInTimeline = locateInTimeline,
            )
        }

        // ccd-android floating rounded Session Menu Bottom Sheet
        SessionMenuSheet(
            page = sheetPage,
            session = session,
            agent = agent,
            nodeTitle = node.node.title,
            workspaceTitle = workspace?.title.orEmpty(),
            showThinking = showThinking,
            onToggleThinking = { showThinking = !showThinking },
            onNavigate = { sheetPage = it },
            onDismiss = { sheetPage = null },
            onSelectModel = { modelId ->
                attempt(tr("Couldn't switch the model")) {
                    api.updateSession(updateSessionRequest { name = session.name; this.model = modelId }).getOrThrow()
                }
            },
            onSelectMode = { modeId ->
                sheetPage = null
                attempt(tr("Couldn't switch the mode")) {
                    api.updateSession(updateSessionRequest { name = session.name; this.mode = modeId }).getOrThrow()
                }
            },
            onSetOption = { optId, optVal ->
                attempt(tr("Couldn't update the options")) {
                    api.updateSession(updateSessionRequest {
                        name = session.name
                        options.put(optId, optVal)
                    }).getOrThrow()
                }
            },
            onTogglePlan = { enabled ->
                attempt(tr("Couldn't switch plan mode")) {
                    api.updateSession(updateSessionRequest { name = session.name; plan = enabled }).getOrThrow()
                }
            },
            onToggleRemote = {
                attempt(tr("Couldn't change Claude Remote Control")) {
                    val response = api.setClaudeRemoteControl(setClaudeRemoteControlRequest {
                        this.session = session.name
                        enabled = !session.claudeRemoteControl.enabled
                    }).getOrThrow()
                    store.putSession(nodeId, response.session)
                }
            },
            onTogglePinned = { pinned ->
                attempt(tr("Couldn't update the pin")) {
                    api.updateSession(updateSessionRequest { name = session.name; this.pinned = pinned }).getOrThrow()
                }
            },
            onRename = { newTitle ->
                sheetPage = null
                attempt(tr("Rename failed")) {
                    api.updateSession(updateSessionRequest { name = session.name; title = newTitle }).getOrThrow()
                }
            },
            onRegenerateTitle = {
                sheetPage = null
                attempt(tr("Couldn't generate a title")) {
                    val res = api.regenerateSessionTitle(regenerateSessionTitleRequest { name = session.name }).getOrThrow()
                    val nextTitle = res.session.title.ifBlank { tr("Updated") }
                    snackbar.showSnackbar(tr("Title updated: {0}", nextTitle))
                }
            },
            onSendSlash = { cmd ->
                sheetPage = null
                scope.launch {
                    val mode = when {
                        running && isDiscussion && cmd == "/summarize" -> SendMode.SEND_MODE_STEER
                        running -> SendMode.SEND_MODE_QUEUE
                        else -> SendMode.SEND_MODE_UNSPECIFIED
                    }
                    sendWithMode(cmd, emptyList(), mode)
                }
            },
            onHandoff = {
                sheetPage = null
                showHandoff = true
            },
            onFork = {
                sheetPage = null
                attempt(tr("Couldn't fork the session")) {
                    val res = api.forkSession(forkSessionRequest {
                        this.session = session.name
                        cutoffTurn = 0
                    }).getOrThrow()
                    store.putSession(nodeId, res.session)
                    nav.push(Route.Session(nodeId, res.session.name))
                }
            },
            onArchive = {
                sheetPage = null
                attempt(tr("Couldn't archive the session")) {
                    api.updateSession(updateSessionRequest { name = session.name; archived = true }).getOrThrow()
                    nav.back()
                }
            },
            onDelete = {
                sheetPage = null
                confirmDelete = true
            },
            knowledgeSummary = wsKnowledge?.takeIf { it.loaded }?.let { k ->
                val activeTodos = k.todos.count { !it.done }
                buildList {
                    if (k.notes.isNotEmpty()) add(tr("{0} notes", k.notes.size))
                    if (activeTodos > 0) add(tr("{0} project to-dos", activeTodos))
                }.joinToString(" · ").takeIf { it.isNotEmpty() }
            },
            onOpenKnowledge = {
                sheetPage = null
                openKnowledge(KnowledgeTab.NOTES, null)
            },
            onOpenDiff = {
                sheetPage = null
                openWorkspaceTools(WorkspaceToolTab.DIFF, null)
            },
            onOpenFiles = {
                sheetPage = null
                openWorkspaceTools(WorkspaceToolTab.FILES, null)
            },
            onOpenPreview = {
                sheetPage = null
                showPreviewPicker = true
            },
        )
    }

    if (showPreviewPicker) {
        PreviewPickerSheet(
            hub = hub,
            nodeId = nodeId,
            online = node.node.state == NodeState.NODE_STATE_ONLINE,
            currentWorkspace = session.workspace,
            workspaces = node.workspaces,
            onDismiss = { showPreviewPicker = false },
            onOpenPort = { port, title ->
                showPreviewPicker = false
                openPreview(port, title)
            },
        )
    }

    inspectingTool?.let { tool ->
        ToolDetailSheet(
            tool = tool,
            onPreviewFile = { relPath ->
                inspectingTool = null
                openWorkspaceTools(WorkspaceToolTab.FILES, relPath)
            },
            onDismiss = { inspectingTool = null },
        )
    }

    if (showHandoff) {
        HandoffBottomSheet(
            store = store,
            hub = hub,
            state = state,
            sourceNodeId = nodeId,
            session = session,
            onDismiss = { showHandoff = false },
            onHandedOff = { targetNode, createdName ->
                showHandoff = false
                nav.push(Route.Session(targetNode, createdName))
            },
        )
    }

    if (confirmDelete) {
        var removeWorktree by remember(session.name) { mutableStateOf(false) }
        AlertDialog(
            onDismissRequest = { confirmDelete = false },
            title = { Text(if (isDiscussion) tr("Delete the discussion room?") else tr("Delete the session?")) },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text(
                        if (isDiscussion) {
                            tr("The record of the discussion room \"{0}\" will be deleted from the node; participants' child sessions are kept and archived automatically.", session.title)
                        } else {
                            tr("The record of \"{0}\" will be deleted from the node.", session.title)
                        },
                    )
                    if (session.worktreePath.isNotBlank()) {
                        Row(
                            Modifier.fillMaxWidth().clickable { removeWorktree = !removeWorktree },
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Checkbox(checked = removeWorktree, onCheckedChange = { removeWorktree = it })
                            Column {
                                Text(tr("Also clean up the Git worktree directory"), style = MaterialTheme.typography.bodySmall)
                                Muted(tr("Only removes it safely when there are no uncommitted changes: {0}", session.worktreeBranch.ifBlank { session.worktreePath }))
                            }
                        }
                    }
                }
            },
            confirmButton = {
                TextButton(onClick = {
                    confirmDelete = false
                    attempt(tr("Couldn't delete the session")) {
                        api.deleteSession(deleteSessionRequest {
                            name = session.name
                            this.removeWorktree = removeWorktree
                        }).getOrThrow()
                        nav.back()
                    }
                }) { Text(tr("Delete"), color = MaterialTheme.colorScheme.error) }
            },
            dismissButton = { TextButton(onClick = { confirmDelete = false }) { Text(tr("Cancel")) } },
        )
    }
}

/**
 * Animated activity bar directly above the Composer:
 * - For Claude sessions: renders the animated pixel Clawd crab (laptop / walk / stretch / snooze / stand)
 *   plus shimmering status text & live elapsed seconds!
 * - For other agents (Antigravity, Codex, Gemini, OpenCode, etc.): renders their real brand icon,
 *   breathing `WorkingMark`, and product-named shimmering status line!
 */
@Composable
private fun AgentActivityStrip(
    session: Session,
    agent: Agent?,
    items: List<Item>,
    online: Boolean,
    running: Boolean,
    warming: Boolean,
    idleMs: Long,
    elapsedSec: Long,
) {
    val extra = LocalExtra.current
    val isClaude = isClaudeAgent(session.agent)
    val isDiscussion = isDiscussionSession(session)
    val product = agentProductName(session.agent, agent?.title.orEmpty())
    val lastItem = items.lastOrNull { it.parentToolId.isEmpty() }
    val latestProgress = items.lastOrNull { it.bodyCase == Item.BodyCase.DISCUSSION_PROGRESS }?.discussionProgress
    val runningTool = lastItem?.takeIf { it.bodyCase == Item.BodyCase.TOOL && it.tool.status == ToolStatus.TOOL_STATUS_RUNNING }?.tool
    val streamingReasoning = lastItem?.bodyCase == Item.BodyCase.REASONING && lastItem.reasoning.streaming
    val telemetry = remember(session.context) { if (session.hasContext()) formatTelemetryShort(session.context) else "" }

    if (!isClaude && !running && !session.attention && telemetry.isBlank()) return

    val statusText = when {
        !online -> tr("Offline · reconnecting")
        session.attention -> tr("Awaiting your decision")
        isDiscussion && running -> latestProgress?.phaseName?.takeIf { it.isNotBlank() }?.let { tr("Discussion room · {0}", it) } ?: tr("The discussion room is progressing…")
        running && runningTool != null -> tr("Running {0}", runningTool.title.ifBlank { runningTool.name })
        running && streamingReasoning -> tr("{0} is thinking deeply…", product)
        running -> tr("{0} is writing…", product)
        isClaude && warming -> tr("Warming up…")
        isClaude && idleMs >= CLAWD_NAP_AFTER_MS -> tr("Taking a nap…")
        else -> product
    }

    val activeShimmer = online && (running || session.attention)

    Row(
        Modifier
            .fillMaxWidth()
            .padding(start = 18.dp, end = 18.dp, top = 2.dp, bottom = 2.dp),
        verticalAlignment = Alignment.Bottom,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        if (isClaude) {
            val pose = clawdPose(
                online = online,
                working = running,
                waiting = session.attention,
                warming = warming,
                idleMs = idleMs,
            )
            Box(
                Modifier.width(68.dp).height(46.dp),
                contentAlignment = Alignment.BottomStart,
            ) {
                val on = Modifier.wrapContentHeight(Alignment.Bottom, unbounded = true).offset(y = 1.dp)
                when (pose) {
                    "laptop" -> Clawd("laptop", ClawdSize.Inline, on, flush = true)
                    "walk" -> Clawd("walk", ClawdSize.Inline, on, flush = true)
                    "stretch" -> Clawd("stretch", ClawdSize.Inline, on, flush = true)
                    "snooze" -> Clawd("snooze", ClawdSize.Inline, on, flush = true)
                    else -> Clawd("front", ClawdSize.Inline, on, rest = 7000, flush = true)
                }
            }
        } else {
            Row(
                Modifier.padding(bottom = 2.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                AgentBrandIcon(agent = session.agent, size = 16.dp)
                if (running || session.attention) {
                    WorkingMark(
                        size = 15.dp,
                        color = if (session.attention) extra.warning else agentBrandTint(session.agent),
                        blocked = session.attention,
                    )
                }
            }
        }

        Row(
            Modifier
                .weight(1f)
                .padding(bottom = 3.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = statusText,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                style = MaterialTheme.typography.labelMedium,
                color = extra.shimmerInk,
                modifier = Modifier
                    .weight(1f, fill = false)
                    .shimmer(extra.shimmerInk, extra.shimmerPeak, on = activeShimmer),
            )
            if (running && elapsedSec > 0L) {
                Text(
                    text = formatLiveDuration(elapsedSec),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }

        if (telemetry.isNotBlank()) {
            Text(
                text = telemetry,
                maxLines = 1,
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(bottom = 3.dp),
            )
        }
    }
}

private fun formatTelemetryShort(ctx: ContextUsage): String = buildList {
    if (ctx.windowTokens > 0 && ctx.usedTokens > 0) {
        add(tr("Context {0}%", ((ctx.usedTokens * 100) / ctx.windowTokens).coerceIn(0, 100)))
    }
    if (ctx.lastTokensPerSec > 0) {
        add("%.0f t/s".format(ctx.lastTokensPerSec))
    }
    if (ctx.costUsd > 0) {
        add(if (ctx.costUsd < 0.01) "$%.3f".format(ctx.costUsd) else "$%.2f".format(ctx.costUsd))
    }
}.joinToString(" · ")

/**
 * Multi-page floating Session Menu Sheet modeled directly on ccd-android's `SessionSheet`,
 * adding Claude quick commands (/compact, /clear), effort/thinking options, model & permission pickers,
 * rename, pin, handoff, fork, archive, and delete.
 */
@Composable
private fun SessionMenuSheet(
    page: String?,
    session: Session,
    agent: Agent?,
    nodeTitle: String,
    workspaceTitle: String,
    showThinking: Boolean,
    onToggleThinking: () -> Unit,
    onNavigate: (String) -> Unit,
    onDismiss: () -> Unit,
    onSelectModel: (String) -> Unit,
    onSelectMode: (String) -> Unit,
    onSetOption: (String, String) -> Unit,
    onTogglePlan: (Boolean) -> Unit,
    onToggleRemote: () -> Unit,
    onTogglePinned: (Boolean) -> Unit,
    onRename: (String) -> Unit,
    onRegenerateTitle: () -> Unit,
    onSendSlash: (String) -> Unit,
    onHandoff: () -> Unit,
    onFork: () -> Unit,
    onArchive: () -> Unit,
    onDelete: () -> Unit,
    knowledgeSummary: String?,
    onOpenKnowledge: () -> Unit,
    onOpenDiff: () -> Unit,
    onOpenFiles: () -> Unit,
    onOpenPreview: () -> Unit,
) {
    val visible = page != null
    val activePage = page ?: "menu"
    val isClaude = isClaudeAgent(session.agent)
    val product = agentProductName(session.agent, agent?.title.orEmpty())
    val extra = LocalExtra.current
    val sheetAccent = if (isClaude) extra.clay else MaterialTheme.colorScheme.primary

    val title = when (activePage) {
        "model" -> tr("Model and options")
        "mode" -> tr("Permission mode")
        "rename" -> tr("Rename session")
        else -> session.title.ifBlank { product }
    }
    val subtitle = when (activePage) {
        "model" -> product
        "mode" -> tr("Controls what {0} may do on its own in this session", product)
        "rename" -> null
        else -> listOf(product, nodeTitle, workspaceTitle).filter { it.isNotBlank() }.joinToString(" · ")
    }

    FloatingSheet(
        visible = visible,
        onDismiss = {
            if (activePage != "menu") onNavigate("menu") else onDismiss()
        },
        title = title,
        subtitle = subtitle,
        leading = if (activePage == "menu") {
            {
                if (isClaude) Clawd("front", unit = ClawdSize.Mark, rest = 7000)
                else AgentBrandIcon(session.agent, 18.dp)
            }
        } else null,
    ) {
        when (activePage) {
            "model" -> {
                var showHidden by remember(session.name) { mutableStateOf(false) }
                val allModels = agent?.modelsList.orEmpty()
                val visibleModels = allModels.filter { !it.hidden || it.id == session.model }
                val hiddenModels = allModels.filter { it.hidden && it.id != session.model }
                val activeModel = session.model.ifBlank { agent?.defaultModel.orEmpty() }

                if (visibleModels.isNotEmpty()) {
                    SurfaceGroup {
                        visibleModels.forEachIndexed { i, m ->
                            if (i > 0) GroupDivider()
                            GroupRow(
                                title = m.title.ifBlank { m.id },
                                note = m.description.takeIf { it.isNotBlank() },
                                trailing = { TickMark(m.id == activeModel, tint = sheetAccent) },
                                onClick = { onSelectModel(m.id) },
                            )
                        }
                        if (hiddenModels.isNotEmpty()) {
                            GroupDivider()
                            GroupRow(
                                title = if (showHidden) tr("Hide more models") else tr("More / older models ({0})", hiddenModels.size),
                                chevron = !showHidden,
                                onClick = { showHidden = !showHidden },
                            )
                            if (showHidden) {
                                hiddenModels.forEach { m ->
                                    GroupDivider()
                                    GroupRow(
                                        title = m.title.ifBlank { m.id },
                                        note = m.description.takeIf { it.isNotBlank() },
                                        trailing = { TickMark(m.id == activeModel, tint = sheetAccent) },
                                        onClick = { onSelectModel(m.id) },
                                    )
                                }
                            }
                        }
                    }
                } else {
                    Muted(tr("This agent doesn't publish a model list."), Modifier.padding(12.dp))
                }

                // Model & agent options (Effort segments, Fast/Thinking switches — just like ccd-android!)
                val opts = activeAgentOptions(agent, session)
                for (opt in opts) {
                    val cur = session.optionsMap[opt.id]?.takeIf { it.isNotBlank() } ?: opt.defaultValue
                    if (opt.choicesCount == 0) {
                        SectionHeading(opt.title.ifBlank { opt.id })
                        SurfaceGroup {
                            val checked = cur.equals("true", ignoreCase = true)
                            GroupRow(
                                title = opt.title.ifBlank { opt.id },
                                note = opt.description.takeIf { it.isNotBlank() },
                                trailing = { GroupSwitch(checked = checked, onCheckedChange = { onSetOption(opt.id, it.toString()) }, accent = sheetAccent) },
                                onClick = { onSetOption(opt.id, (!checked).toString()) },
                            )
                        }
                    } else if (opt.choicesCount <= 4) {
                        SectionHeading(opt.title.ifBlank { opt.id })
                        SegmentedPill(
                            options = opt.choicesList.map { it.id to it.title.ifBlank { it.id } },
                            selected = cur,
                            onSelect = { onSetOption(opt.id, it) },
                            modifier = Modifier.fillMaxWidth(),
                            height = 40.dp,
                        )
                    } else {
                        SectionHeading(opt.title.ifBlank { opt.id })
                        SurfaceGroup {
                            opt.choicesList.forEachIndexed { idx, ch ->
                                if (idx > 0) GroupDivider()
                                GroupRow(
                                    title = ch.title.ifBlank { ch.id },
                                    note = ch.description.takeIf { it.isNotBlank() },
                                    trailing = { TickMark(ch.id == cur, tint = sheetAccent) },
                                    onClick = { onSetOption(opt.id, ch.id) },
                                )
                            }
                        }
                    }
                }
            }

            "mode" -> {
                val modes = agent?.modesList.orEmpty()
                val activeMode = session.mode.ifBlank { agent?.defaultMode.orEmpty() }
                if (modes.isNotEmpty()) {
                    SurfaceGroup {
                        modes.forEachIndexed { i, m ->
                            if (i > 0) GroupDivider()
                            GroupRow(
                                title = m.title.ifBlank { m.id },
                                note = m.description.takeIf { it.isNotBlank() },
                                titleColor = modeLevelColor(m.level),
                                trailing = { TickMark(m.id == activeMode, tint = sheetAccent) },
                                onClick = { onSelectMode(m.id) },
                            )
                        }
                    }
                } else {
                    Muted(tr("This agent doesn't publish permission modes."), Modifier.padding(12.dp))
                }
            }

            "rename" -> {
                var draftTitle by remember(session.name, session.title) { mutableStateOf(session.title) }
                OutlinedTextField(
                    value = draftTitle,
                    onValueChange = { draftTitle = it },
                    label = { Text(tr("Session name")) },
                    singleLine = true,
                    shape = ControlShape,
                    modifier = Modifier.fillMaxWidth(),
                )
                Row(
                    Modifier.fillMaxWidth().padding(top = 12.dp),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    OutlinedButton(
                        onClick = { onNavigate("menu") },
                        shape = CircleShape,
                        modifier = Modifier.weight(1f),
                    ) { Text(tr("Cancel")) }
                    Button(
                        onClick = { onRename(draftTitle.trim()) },
                        enabled = draftTitle.isNotBlank(),
                        shape = CircleShape,
                        modifier = Modifier.weight(1f),
                    ) { Text(tr("Save")) }
                }
            }

            else -> {
                // Group 1: Model, Permission Mode, Plan toggle
                val modeObj = currentModeObj(agent, session)
                val activeOpts = activeAgentOptions(agent, session)
                val optSummary = activeOpts.mapNotNull { opt ->
                    val v = session.optionsMap[opt.id]?.takeIf { it.isNotBlank() } ?: opt.defaultValue
                    if (opt.choicesCount > 0) opt.choicesList.firstOrNull { it.id == v }?.title else null
                }.firstOrNull()
                val modelValue = listOfNotNull(currentModelTitle(agent, session), optSummary).joinToString(" · ")

                if (agent != null && session.codexCloudThreadId.isBlank() && !isDiscussionSession(session) &&
                    (agent.modelsCount > 0 || activeOpts.isNotEmpty() || agent.modesCount > 0 || agent.supportsPlan)
                ) {
                    SurfaceGroup {
                        if (agent.modelsCount > 0 || activeOpts.isNotEmpty()) {
                            GroupRow(
                                title = tr("Model and options"),
                                value = modelValue,
                                chevron = true,
                                leading = { Icon(Icons.Filled.Settings, null, Modifier.size(18.dp), tint = sheetAccent) },
                                onClick = { onNavigate("model") },
                            )
                            if (agent.modesCount > 0 || agent.supportsPlan) GroupDivider(50.dp)
                        }
                        if (agent.modesCount > 0) {
                            GroupRow(
                                title = tr("Permission mode"),
                                value = modeObj?.title ?: session.mode.ifBlank { tr("Default") },
                                titleColor = MaterialTheme.colorScheme.onSurface,
                                chevron = true,
                                leading = { Dot(modeLevelColor(modeObj?.level), 9.dp) },
                                onClick = { onNavigate("mode") },
                            )
                            if (agent.supportsPlan) GroupDivider(50.dp)
                        }
                        if (agent.supportsPlan) {
                            GroupRow(
                                title = tr("Plan mode"),
                                note = tr("Writes a plan first and changes code only after you approve it"),
                                trailing = { GroupSwitch(checked = session.plan, onCheckedChange = onTogglePlan, accent = sheetAccent) },
                                onClick = { onTogglePlan(!session.plan) },
                            )
                        }
                    }
                }

                if (isDiscussionSession(session)) {
                    SectionHeading(tr("Discussion room controls"))
                    SurfaceGroup {
                        GroupRow(
                            title = tr("Summarize now (/summarize)"),
                            note = tr("Skip the remaining rounds; the chair summarizes agreements and disagreements now"),
                            leading = { AgentBrandIcon(DISCUSSION_AGENT_ID, 17.dp) },
                            onClick = { onSendSlash("/summarize") },
                        )
                    }
                }

                // Group 2: Claude Code ccd-android style quick menu!
                if (isClaude) {
                    SectionHeading(tr("Claude Code quick menu"))
                    SurfaceGroup {
                        if (!session.hasArchiveTime() && !session.readOnly) {
                            GroupRow(
                                title = if (session.claudeRemoteControl.enabled) tr("Turn off Claude Remote Control") else tr("Turn on Claude Remote Control"),
                                note = if (session.claudeRemoteControl.pending) tr("Updating Claude Remote Control…") else null,
                                onClick = { if (!session.claudeRemoteControl.pending) onToggleRemote() },
                            )
                            GroupDivider(50.dp)
                        }
                        GroupRow(
                            title = tr("Compact context (/compact)"),
                            note = tr("Summarize the conversation history to free up the context window"),
                            leading = { ClaudeSparkIcon(size = 17.dp) },
                            onClick = { onSendSlash("/compact") },
                        )
                        GroupDivider(50.dp)
                        GroupRow(
                            title = tr("Clear context (/clear)"),
                            note = tr("Reset the context in this session and start over"),
                            leading = { Icon(Icons.Filled.Refresh, null, Modifier.size(18.dp), tint = extra.clay) },
                            onClick = { onSendSlash("/clear") },
                        )
                    }
                }

                // Group 3: Workspace Tools & Session Lifecycle (exact ccd-android layout!)
                val openAppearance = LocalOpenAppearance.current
                SectionHeading(tr("Workspace and display"))
                SurfaceGroup {
                    GroupRow(
                        title = tr("Project knowledge"),
                        note = tr("Notes, project to-dos, plans and native memory rules"),
                        value = knowledgeSummary,
                        leading = { Icon(Icons.Outlined.Description, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.primary) },
                        chevron = true,
                        onClick = onOpenKnowledge,
                    )
                    GroupDivider(50.dp)
                    GroupRow(
                        title = tr("View Git diff"),
                        note = tr("View uncommitted changes, file diffs and recent commits"),
                        chevron = true,
                        onClick = onOpenDiff,
                    )
                    GroupDivider(16.dp)
                    GroupRow(
                        title = tr("Browse and preview files"),
                        note = tr("Browse workspace directories, search files, preview code / Markdown / images"),
                        chevron = true,
                        onClick = onOpenFiles,
                    )
                    GroupDivider(16.dp)
                    GroupRow(
                        title = tr("Web preview"),
                        note = tr("Forward the node's dev server to this phone to render and annotate pages"),
                        chevron = true,
                        onClick = onOpenPreview,
                    )
                    GroupDivider(16.dp)
                    GroupRow(
                        title = tr("Appearance and system colors"),
                        note = tr("Adjust the background, pure-black mode and accent color freely"),
                        leading = { Dot(MaterialTheme.colorScheme.primary, 10.dp) },
                        chevron = true,
                        onClick = {
                            onDismiss()
                            openAppearance()
                        },
                    )
                    GroupDivider(50.dp)
                    GroupRow(
                        title = tr("Show thinking"),
                        note = tr("Expand or hide the agent's reasoning blocks"),
                        trailing = { GroupSwitch(checked = showThinking, onCheckedChange = { onToggleThinking() }, accent = sheetAccent) },
                        onClick = onToggleThinking,
                    )
                    GroupDivider(50.dp)
                    GroupRow(
                        title = if (session.titleGenerating) tr("Generating a title…") else tr("AI title"),
                        note = tr("Like T3code, summarize a concise title from the current conversation"),
                        leading = {
                            if (session.titleGenerating) {
                                CircularProgressIndicator(
                                    modifier = Modifier.size(16.dp),
                                    strokeWidth = 1.8.dp,
                                    color = MaterialTheme.colorScheme.primary,
                                )
                            } else {
                                Icon(Icons.Filled.Refresh, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.primary)
                            }
                        },
                        enabled = !session.titleGenerating,
                        onClick = onRegenerateTitle,
                    )
                    GroupDivider(50.dp)
                    GroupRow(
                        title = tr("Rename session"),
                        leading = { Icon(Icons.Filled.Edit, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) },
                        chevron = true,
                        onClick = { onNavigate("rename") },
                    )
                    GroupDivider(50.dp)
                    GroupRow(
                        title = tr("Context handoff (Handoff)"),
                        note = tr("Continue on another agent or machine with zero extra tokens"),
                        leading = { Icon(Icons.AutoMirrored.Filled.ArrowForward, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.primary) },
                        chevron = true,
                        onClick = onHandoff,
                    )
                    if (!isDiscussionSession(session)) {
                        GroupDivider(50.dp)
                        GroupRow(
                            title = tr("Fork this session"),
                            note = tr("Keep the current progress and branch off a separate copy"),
                            leading = { Icon(Icons.Filled.Add, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) },
                            onClick = onFork,
                        )
                    }
                    GroupDivider(50.dp)
                    GroupRow(
                        title = tr("Pin session"),
                        leading = { Icon(Icons.Filled.Star, null, Modifier.size(18.dp), tint = if (session.pinned) extra.warning else MaterialTheme.colorScheme.onSurfaceVariant) },
                        trailing = { GroupSwitch(checked = session.pinned, onCheckedChange = onTogglePinned, accent = sheetAccent) },
                        onClick = { onTogglePinned(!session.pinned) },
                    )
                    GroupDivider(50.dp)
                    GroupRow(
                        title = tr("Archive session"),
                        note = tr("Hidden from the home list; the record stays on the node"),
                        leading = { Icon(Icons.AutoMirrored.Filled.ArrowBack, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) },
                        onClick = onArchive,
                    )
                    GroupDivider(50.dp)
                    GroupRow(
                        title = tr("Delete session"),
                        titleColor = MaterialTheme.colorScheme.error,
                        leading = { Icon(Icons.Filled.Delete, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.error) },
                        onClick = onDelete,
                    )
                }
            }
        }
    }
}

/** Live pinned notes/plans strip above the Composer, omitting deleted resources. */
@Composable
private fun PinnedKnowledgeDock(
    pins: List<ResolvedPin>,
    onOpen: (ResolvedPin) -> Unit,
    onUnpin: (ResolvedPin) -> Unit,
) {
    val extra = LocalExtra.current
    LazyRow(
        Modifier
            .fillMaxWidth()
            .padding(horizontal = 12.dp, vertical = 4.dp),
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        items(pins, key = { it.name }) { pin ->
            Row(
                Modifier
                    .widthIn(max = 220.dp)
                    .clip(CircleShape)
                    .background(extra.clay.copy(alpha = 0.14f))
                    .border(1.dp, extra.clay.copy(alpha = 0.30f), CircleShape)
                    .clickable { onOpen(pin) }
                    .padding(start = 10.dp, end = 6.dp, top = 5.dp, bottom = 5.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(5.dp),
            ) {
                Icon(Icons.Outlined.PushPin, contentDescription = null, modifier = Modifier.size(13.dp), tint = extra.clayEmphasized)
                Text(
                    text = pin.title,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    style = MaterialTheme.typography.labelSmall,
                    color = extra.clayEmphasized,
                    modifier = Modifier.weight(1f, fill = false),
                )
                Icon(
                    Icons.Filled.Close,
                    contentDescription = tr("Unpin"),
                    modifier = Modifier
                        .size(14.dp)
                        .clip(CircleShape)
                        .clickable { onUnpin(pin) },
                    tint = extra.clayEmphasized,
                )
            }
        }
    }
}

/** Server-backed pending follow-up queue rendered above the Composer, synced across Web & Android. */
@Composable
private fun QueuedMessagesStrip(
    queued: List<QueuedMessage>,
    onSteer: (QueuedMessage) -> Unit,
    onDelete: (QueuedMessage) -> Unit,
) {
    Column(
        Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 4.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        for (q in queued) {
            Row(
                Modifier
                    .fillMaxWidth()
                    .raisedSurface(ControlShape, lift = 2.dp)
                    .padding(start = 12.dp, end = 4.dp, top = 4.dp, bottom = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(tr("Queued"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.primary)
                Text(
                    q.text.ifBlank { tr("{0} attachments", q.attachmentsCount) },
                    Modifier.weight(1f),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    style = MaterialTheme.typography.bodySmall,
                )
                TextButton(
                    onClick = { onSteer(q) },
                    contentPadding = PaddingValues(horizontal = 8.dp, vertical = 0.dp),
                ) {
                    Text(tr("Interject now"), style = MaterialTheme.typography.labelSmall)
                }
                IconButton(onClick = { onDelete(q) }, modifier = Modifier.size(28.dp)) {
                    Icon(Icons.Filled.Close, contentDescription = tr("Remove from queue"), modifier = Modifier.size(15.dp))
                }
            }
        }
    }
}

private data class QuickTab(val nodeId: String, val session: Session, val tag: String?)

@Composable
private fun QuickSessionStrip(
    state: AppState,
    nodeId: String,
    session: Session,
    onSelect: (String, String) -> Unit,
) {
    val tabs = remember(state.nodes, nodeId, session.name) {
        val seen = HashSet<String>()
        val out = ArrayList<QuickTab>()
        fun add(nid: String, s: Session?, tag: String?) {
            if (s == null || s.hasArchiveTime()) return
            val key = "$nid/${s.name}"
            if (seen.add(key)) out.add(QuickTab(nid, s, tag))
        }
        if (session.hasParent() && session.parent.session.isNotBlank()) {
            val pn = session.parent.nodeId.ifBlank { nodeId }
            add(pn, state.nodes[pn]?.sessions?.get(session.parent.session), tr("Parent"))
        }
        add(nodeId, session, null)
        for ((nid, data) in state.nodes) {
            for (s in data.sessions.values.sortedByDescending { it.updateTime.seconds }) {
                if (s.hasParent() && s.parent.session == session.name && s.parent.nodeId.ifBlank { nid } == nodeId) {
                    add(nid, s, tr("Child"))
                }
            }
        }
        val sameWs = state.nodes[nodeId]?.sessions?.values
            ?.filter { it.workspace == session.workspace && !it.hasArchiveTime() }
            ?.sortedByDescending { it.updateTime.seconds }
            .orEmpty()
        for (s in sameWs) {
            if (out.size >= 8) break
            add(nodeId, s, null)
        }
        out
    }
    if (tabs.size < 2) return
    val extra = LocalExtra.current
    LazyRow(
        Modifier.fillMaxWidth().padding(bottom = 4.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        items(tabs, key = { "${it.nodeId}/${it.session.name}" }) { tab ->
            val selected = tab.nodeId == nodeId && tab.session.name == session.name
            val prefix = tab.tag?.let { "$it · " } ?: ""
            PillChip(
                label = "$prefix${tab.session.title}",
                onClick = { onSelect(tab.nodeId, tab.session.name) },
                leading = { AgentBrandIcon(tab.session.agent, 15.dp) },
                textColor = if (selected) MaterialTheme.colorScheme.onPrimaryContainer else MaterialTheme.colorScheme.onSurface,
                containerColor = if (selected) MaterialTheme.colorScheme.primaryContainer else extra.raised,
                borderColor = if (selected) MaterialTheme.colorScheme.primary.copy(alpha = 0.35f) else extra.ring,
                modifier = Modifier.widthIn(max = 176.dp),
            )
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun HandoffBottomSheet(
    store: Store,
    hub: Hub,
    state: AppState,
    sourceNodeId: String,
    session: Session,
    onDismiss: () -> Unit,
    onHandedOff: (targetNodeId: String, sessionName: String) -> Unit,
) {
    val onlineNodes = remember(state.nodes) {
        state.nodes.entries.filter { it.value.node.state == NodeState.NODE_STATE_ONLINE }.map { it.key to it.value }
    }
    var targetNodeId by remember { mutableStateOf(sourceNodeId) }
    val targetNode = state.nodes[targetNodeId]
    val targetAgents = remember(targetNode) { targetNode?.agents.orEmpty().filter { it.unavailableReason.isBlank() } }
    val targetWorkspaces = remember(targetNode) { targetNode?.workspaces?.values?.sortedBy { it.createTime.seconds }.orEmpty() }
    var targetWorkspace by remember { mutableStateOf(session.workspace) }
    var targetAgentId by remember {
        mutableStateOf(
            targetAgents.firstOrNull { it.id != session.agent }?.id
                ?: targetAgents.firstOrNull()?.id
                ?: session.agent,
        )
    }
    val chosenAgent = targetAgents.firstOrNull { it.id == targetAgentId } ?: targetAgents.firstOrNull()
    var targetModel by remember(targetNodeId, chosenAgent?.id) { mutableStateOf(chosenAgent?.defaultModel ?: "") }
    var submitting by remember { mutableStateOf(false) }
    val attempt = rememberAttempt()
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)

    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier.fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .navigationBarsPadding()
                .padding(horizontal = 20.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(tr("Context handoff"), style = MaterialTheme.typography.titleMedium)
            Muted(tr("Packs the current session's context deterministically with zero extra tokens and continues in a new session; the original session is unaffected."))

            if (onlineNodes.size > 1) {
                Text(tr("Target machine"), style = MaterialTheme.typography.labelMedium)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    for ((nid, data) in onlineNodes) {
                        FilterChip(
                            selected = nid == targetNodeId,
                            onClick = {
                                targetNodeId = nid
                                targetWorkspace = if (nid == sourceNodeId) session.workspace else data.workspaces.keys.firstOrNull().orEmpty()
                                val agents = data.agents.filter { it.unavailableReason.isBlank() }
                                targetAgentId = agents.firstOrNull { it.id == targetAgentId }?.id ?: agents.firstOrNull()?.id.orEmpty()
                            },
                            label = { Text(data.node.title) },
                        )
                    }
                }
            }

            if (targetWorkspaces.size > 1) {
                OptionPicker(
                    value = targetWorkspace,
                    options = targetWorkspaces.map { it.name to it.title },
                    label = tr("Workspaces"),
                ) { targetWorkspace = it }
            }

            Text(tr("Target agent"), style = MaterialTheme.typography.labelMedium)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                for (a in targetAgents) {
                    FilterChip(
                        selected = a.id == chosenAgent?.id,
                        onClick = {
                            targetAgentId = a.id
                            targetModel = a.defaultModel
                        },
                        leadingIcon = { AgentBrandIcon(a.id, 16.dp) },
                        label = { Text(agentProductName(a.id, a.title)) },
                    )
                }
            }

            if (chosenAgent != null && chosenAgent.modelsCount > 0) {
                val visibleModels = chosenAgent.modelsList.filter { !it.hidden }
                if (visibleModels.isNotEmpty()) {
                    OptionPicker(
                        value = targetModel.ifBlank { chosenAgent.defaultModel },
                        options = visibleModels.map { it.id to it.title },
                        label = tr("Model"),
                    ) { targetModel = it }
                }
            }

            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                OutlinedButton(onClick = onDismiss, shape = CircleShape) { Text(tr("Cancel")) }
                Spacer(Modifier.size(8.dp))
                Button(
                    enabled = chosenAgent != null && targetWorkspace.isNotBlank() && !submitting,
                    shape = CircleShape,
                    onClick = {
                        submitting = true
                        attempt(tr("Couldn't hand off the context")) {
                            try {
                                val res = hub.orchestration.handoffSession(handoffSessionRequest {
                                    sourceNode = sourceNodeId
                                    sourceSession = session.name
                                    this.targetNode = targetNodeId
                                    this.targetWorkspace = targetWorkspace
                                    targetAgent = chosenAgent!!.id
                                    this.targetModel = targetModel
                                }).getOrThrow()
                                store.putSession(res.targetNode, res.session)
                                onHandedOff(res.targetNode, res.session.name)
                            } finally {
                                submitting = false
                            }
                        }
                    },
                ) {
                    Text(if (submitting) tr("Handing off…") else tr("Start handoff"))
                }
            }
            Spacer(Modifier.height(12.dp))
        }
    }
}

private data class DraftAttachment(
    val key: Long,
    val name: String,
    val size: Long = 0L,
    val uploaded: UploadedAttachment? = null,
    val preview: ImageBitmap? = null,
)

/**
 * Floating elevated message composer matching ccd-android's tactile card styling,
 * supporting attachments, `/` slash commands & skills, server-side queue, and long-press steering.
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
fun Composer(
    placeholder: String,
    running: Boolean,
    onSend: suspend (text: String, attachments: List<String>) -> Boolean,
    onStop: () -> Unit,
    onSteer: (suspend (text: String, attachments: List<String>) -> Boolean)? = null,
    allowQueueWhileRunning: Boolean = false,
    extraHasContent: Boolean = false,
    text: String? = null,
    onTextChange: ((String) -> Unit)? = null,
    commands: List<SlashMenuItem> = emptyList(),
    mentionParticipants: List<DiscussionParticipant> = emptyList(),
    discussionMode: DiscussionMode? = null,
    enabled: Boolean = true,
    accentColor: Color = MaterialTheme.colorScheme.primary,
    onTypingActivity: ((focused: Boolean, typed: Boolean) -> Unit)? = null,
    hub: Hub? = null,
    nodeId: String? = null,
    options: @Composable () -> Unit,
) {
    var ownText by rememberSaveable { mutableStateOf("") }
    val currentText = text ?: ownText
    val setText: (String) -> Unit = { next ->
        if (onTextChange != null) onTextChange(next) else ownText = next
    }
    var sending by remember { mutableStateOf(false) }
    val drafts = remember(nodeId) { mutableStateListOf<DraftAttachment>() }
    var nextKey by remember { mutableStateOf(0L) }
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val snackbar = LocalSnackbar.current
    val haptic = LocalHapticFeedback.current
    val extra = LocalExtra.current
    val focus = remember { FocusRequester() }
    val keyboard = LocalSoftwareKeyboardController.current
    var hadFocus by remember { mutableStateOf(false) }

    val picker = rememberLauncherForActivityResult(ActivityResultContracts.OpenMultipleDocuments()) { uris ->
        val targetHub = hub ?: return@rememberLauncherForActivityResult
        val targetNode = nodeId ?: return@rememberLauncherForActivityResult
        for (uri in uris) {
            val key = ++nextKey
            val (name, size) = queryFileMeta(context.contentResolver, uri)
            val mime = context.contentResolver.getType(uri)
            drafts += DraftAttachment(key = key, name = name, size = size)
            scope.launch {
                try {
                    val bytes = withContext(Dispatchers.IO) { readUriBytes(context.contentResolver, uri) }
                    val uploaded = targetHub.uploadAttachment(targetNode, name, mime, bytes)
                    val preview = if (uploaded.mimeType.startsWith("image/")) {
                        withContext(Dispatchers.Default) { decodeSampledBitmap(bytes, 256) }
                    } else {
                        null
                    }
                    val idx = drafts.indexOfFirst { it.key == key }
                    if (idx >= 0) {
                        drafts[idx] = drafts[idx].copy(
                            name = uploaded.name,
                            size = uploaded.size,
                            uploaded = uploaded,
                            preview = preview,
                        )
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    drafts.removeAll { it.key == key }
                    snackbar.showSnackbar(tr("Couldn't upload {0}: {1}", name, reason(e)))
                }
            }
        }
    }

    val uploading = drafts.any { it.uploaded == null }
    val readyIds = drafts.mapNotNull { it.uploaded?.id }
    val hasContent = currentText.isNotBlank() || readyIds.isNotEmpty() || extraHasContent
    val canSubmit = enabled && !sending && !uploading && hasContent

    val slashQuery = slashQueryOf(currentText)
    val matchedCommands = remember(slashQuery, commands) {
        if (slashQuery == null) emptyList()
        else commands.filter {
            slashQuery.isEmpty() ||
                it.name.contains(slashQuery, ignoreCase = true) ||
                it.description.contains(slashQuery, ignoreCase = true)
        }.take(8)
    }

    val mentionQuery = if (mentionParticipants.isNotEmpty() && matchedCommands.isEmpty()) mentionQueryOf(currentText) else null
    val matchedMentions = remember(mentionQuery, mentionParticipants) {
        if (mentionQuery == null) emptyList()
        else mentionParticipants.filter { p ->
            mentionQuery.isEmpty() ||
                p.name.contains(mentionQuery, ignoreCase = true) ||
                p.id.contains(mentionQuery, ignoreCase = true) ||
                p.role.contains(mentionQuery, ignoreCase = true)
        }.take(8)
    }

    fun dispatch(action: suspend (String, List<String>) -> Boolean) {
        if (!canSubmit) return
        val trimmed = currentText.trim()
        val ids = readyIds.toList()
        sending = true
        scope.launch {
            val ok = try {
                action(trimmed, ids)
            } finally {
                sending = false
            }
            if (ok) {
                setText("")
                drafts.clear()
            }
        }
    }

    Column(Modifier.fillMaxWidth().navigationBarsPadding()) {
        if (matchedCommands.isNotEmpty()) {
            Column(
                Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 4.dp)
                    .raisedSurface(CardShape, lift = 8.dp)
                    .heightIn(max = 220.dp)
                    .verticalScroll(rememberScrollState()),
            ) {
                matchedCommands.forEachIndexed { idx, cmd ->
                    if (idx > 0) GroupDivider(14.dp)
                    Column(
                        Modifier
                            .fillMaxWidth()
                            .clickable { setText("/${cmd.name} ") }
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                    ) {
                        Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                            Text("/${cmd.name}", style = Mono, fontWeight = FontWeight.SemiBold, color = accentColor)
                            if (cmd.argumentHint.isNotBlank()) {
                                Text(cmd.argumentHint, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                        }
                        if (cmd.description.isNotBlank()) {
                            Text(
                                cmd.description,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
            }
        }

        if (matchedMentions.isNotEmpty()) {
            Column(
                Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 4.dp)
                    .raisedSurface(CardShape, lift = 8.dp)
                    .heightIn(max = 220.dp)
                    .verticalScroll(rememberScrollState()),
            ) {
                matchedMentions.forEachIndexed { idx, p ->
                    if (idx > 0) GroupDivider(14.dp)
                    val displayName = p.name.ifBlank { p.id }
                    Row(
                        Modifier
                            .fillMaxWidth()
                            .clickable { setText(applyMentionCompletion(currentText, displayName)) }
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        AgentBrandIcon(p.agent, 18.dp)
                        Text(
                            "@$displayName",
                            style = MaterialTheme.typography.bodyMedium,
                            fontWeight = FontWeight.SemiBold,
                            color = accentColor,
                            modifier = Modifier.weight(1f),
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        Text(
                            discussionMode?.let { discussionRoleLabel(it, p.role) }.orEmpty(),
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
            }
        }

        // Elevated floating composer card
        Column(
            Modifier
                .fillMaxWidth()
                .padding(start = 12.dp, end = 12.dp, top = 2.dp, bottom = 10.dp)
                .raisedSurface(LargeShape, lift = 12.dp),
        ) {
            if (drafts.isNotEmpty()) {
                LazyRow(
                    contentPadding = PaddingValues(start = 14.dp, end = 14.dp, top = 12.dp, bottom = 4.dp),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    items(drafts, key = { it.key }) { draft ->
                        DraftAttachmentChip(draft) { drafts.removeAll { it.key == draft.key } }
                    }
                }
            }

            Box(
                Modifier
                    .fillMaxWidth()
                    .pointerInput(enabled) {
                        if (enabled) detectTapGestures { focus.requestFocus(); keyboard?.show() }
                    }
                    .padding(start = 16.dp, end = 16.dp, top = 14.dp, bottom = 8.dp),
                contentAlignment = Alignment.CenterStart,
            ) {
                BasicTextField(
                    value = currentText,
                    onValueChange = {
                        setText(it)
                        onTypingActivity?.invoke(true, true)
                    },
                    enabled = enabled,
                    maxLines = 6,
                    textStyle = MaterialTheme.typography.bodyLarge.copy(color = MaterialTheme.colorScheme.onSurface),
                    cursorBrush = SolidColor(accentColor),
                    modifier = Modifier
                        .fillMaxWidth()
                        .focusRequester(focus)
                        .onFocusChanged { f ->
                            if (f.isFocused && !hadFocus) onTypingActivity?.invoke(true, false)
                            else if (!f.isFocused && hadFocus) onTypingActivity?.invoke(false, false)
                            hadFocus = f.isFocused
                        },
                    decorationBox = { inner ->
                        Box {
                            if (currentText.isEmpty()) {
                                Text(
                                    placeholder,
                                    style = MaterialTheme.typography.bodyLarge,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.68f),
                                )
                            }
                            inner()
                        }
                    },
                )
            }

            if (running && allowQueueWhileRunning && currentText.isNotBlank() && !currentText.startsWith("/")) {
                Text(
                    tr("Sending queues automatically · long-press send to interject now"),
                    Modifier.padding(horizontal = 16.dp).padding(bottom = 4.dp),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }

            Row(
                Modifier
                    .fillMaxWidth()
                    .padding(start = 8.dp, end = 8.dp, bottom = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                if (hub != null && nodeId != null) {
                    RoundIconBtn(
                        icon = Icons.Filled.Add,
                        contentDescription = tr("Add images or files"),
                        onClick = { picker.launch(arrayOf("*/*")) },
                        size = 36.dp,
                        iconSize = 18.dp,
                        flat = true,
                        enabled = enabled,
                    )
                }
                Row(
                    Modifier
                        .weight(1f)
                        .horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) { options() }

                val showStop = running && (!allowQueueWhileRunning || !hasContent)
                AnimatedContent(
                    targetState = showStop,
                    transitionSpec = {
                        (fadeIn(tween(120)) + scaleIn(tween(150, easing = EaseSnap), initialScale = 0.7f)) togetherWith fadeOut(tween(80))
                    },
                    label = "composerKey",
                ) { stopMode ->
                    val src = remember { MutableInteractionSource() }
                    if (stopMode) {
                        Box(
                            Modifier
                                .size(38.dp)
                                .pressFeel(src, HapticFeedbackType.LongPress, 0.9f)
                                .clip(CircleShape)
                                .background(MaterialTheme.colorScheme.onSurface)
                                .semantics {
                                    contentDescription = tr("Stop")
                                    role = Role.Button
                                }
                                .clickable(interactionSource = src, indication = null, onClick = onStop),
                            contentAlignment = Alignment.Center,
                        ) {
                            Box(
                                Modifier
                                    .size(12.dp)
                                    .clip(RoundedCornerShape(3.dp))
                                    .background(MaterialTheme.colorScheme.surface),
                            )
                        }
                    } else {
                        val bg = if (canSubmit) accentColor else extra.chip
                        val fg = if (canSubmit) contrastForeground(accentColor) else MaterialTheme.colorScheme.onSurfaceVariant
                        Box(
                            Modifier
                                .size(38.dp)
                                .pressFeel(src, if (canSubmit) HapticFeedbackType.TextHandleMove else null, 0.9f)
                                .clip(CircleShape)
                                .background(bg)
                                .semantics {
                                    contentDescription = if (running && allowQueueWhileRunning) tr("Queue (long-press to interject now)") else tr("Send")
                                    role = Role.Button
                                }
                                .combinedClickable(
                                    interactionSource = src,
                                    indication = null,
                                    enabled = canSubmit,
                                    onClick = { dispatch(onSend) },
                                    onLongClick = if (running && allowQueueWhileRunning && onSteer != null) {
                                        {
                                            haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                                            dispatch(onSteer)
                                        }
                                    } else null,
                                ),
                            contentAlignment = Alignment.Center,
                        ) {
                            Icon(Icons.AutoMirrored.Filled.Send, contentDescription = null, tint = fg, modifier = Modifier.size(17.dp))
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun DraftAttachmentChip(draft: DraftAttachment, onRemove: () -> Unit) {
    val shape = ControlShape
    val extra = LocalExtra.current
    Row(
        Modifier
            .widthIn(max = 220.dp)
            .clip(shape)
            .border(1.dp, extra.rule, shape)
            .background(extra.chip)
            .padding(start = 6.dp, end = 4.dp, top = 4.dp, bottom = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        when {
            draft.preview != null -> Image(
                bitmap = draft.preview,
                contentDescription = draft.name,
                contentScale = ContentScale.Crop,
                modifier = Modifier.size(32.dp).clip(RoundedCornerShape(8.dp)),
            )
            draft.uploaded == null -> CircularProgressIndicator(Modifier.size(14.dp), strokeWidth = 1.5.dp)
        }
        Column(Modifier.weight(1f, fill = false)) {
            Text(draft.name, maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.bodySmall)
            if (draft.size > 0) {
                Text(formatBytes(draft.size), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        Icon(
            Icons.Filled.Close,
            contentDescription = tr("Remove {0}", draft.name),
            modifier = Modifier.size(18.dp).clickable(onClick = onRemove).padding(2.dp),
            tint = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

private const val MAX_ATTACHMENT_BYTES = 50 * 1024 * 1024

private fun queryFileMeta(resolver: ContentResolver, uri: Uri): Pair<String, Long> {
    var name: String? = null
    var size = 0L
    resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { c ->
        if (c.moveToFirst()) {
            val nameIdx = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
            if (nameIdx >= 0 && !c.isNull(nameIdx)) name = c.getString(nameIdx)
            val sizeIdx = c.getColumnIndex(OpenableColumns.SIZE)
            if (sizeIdx >= 0 && !c.isNull(sizeIdx)) size = c.getLong(sizeIdx)
        }
    }
    return (name?.takeIf { it.isNotBlank() } ?: uri.lastPathSegment?.substringAfterLast('/') ?: "file") to size
}

private fun readUriBytes(resolver: ContentResolver, uri: Uri): ByteArray {
    val stream = resolver.openInputStream(uri) ?: throw IOException(tr("Couldn't open the file"))
    stream.use { input ->
        val out = ByteArrayOutputStream()
        val buf = ByteArray(16 * 1024)
        var total = 0
        while (true) {
            val n = input.read(buf)
            if (n < 0) break
            total += n
            if (total > MAX_ATTACHMENT_BYTES) throw IOException(tr("The file is over the 50 MB limit"))
            out.write(buf, 0, n)
        }
        return out.toByteArray()
    }
}

/**
 * Pending web annotation cards docked above the Composer. Each card can have its
 * cropped screenshot removed or be deleted individually before sending.
 */
@Composable
private fun WebAnnotationDock(
    annotations: List<WebAnnotation>,
    onRemove: (String) -> Unit,
    onRemoveScreenshot: (String) -> Unit,
    onClear: () -> Unit,
) {
    val extra = LocalExtra.current
    Column(
        Modifier
            .fillMaxWidth()
            .padding(horizontal = 12.dp, vertical = 4.dp),
        verticalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Row(
            Modifier.fillMaxWidth().padding(horizontal = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                tr("Page annotations ({0})", annotations.size),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (annotations.size > 1) {
                Text(
                    tr("Clear annotations"),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.primary,
                    modifier = Modifier
                        .clip(RoundedCornerShape(6.dp))
                        .clickable(onClick = onClear)
                        .padding(horizontal = 6.dp, vertical = 2.dp),
                )
            }
        }
        LazyRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            contentPadding = PaddingValues(horizontal = 2.dp),
        ) {
            items(annotations.size, key = { annotations[it].id }) { idx ->
                val ann = annotations[idx]
                val title = ann.element?.let { el ->
                    "<${el.tag}>${if (el.text.isNotEmpty()) " \"${el.text}\"" else ""}"
                } ?: tr("Selected area {0}×{1}", ann.bounds.width.roundToInt(), ann.bounds.height.roundToInt())
                val detail = ann.element?.let { el ->
                    el.source.ifEmpty { el.selector }
                } ?: if (ann.ancestorSelector.isNotEmpty() &&
                    !ann.ancestorSelector.equals("body", ignoreCase = true) &&
                    !ann.ancestorSelector.equals("html", ignoreCase = true)
                ) {
                    ann.ancestorSelector
                } else {
                    tr("{0} elements", ann.items.size)
                }
                val hasShot = ann.includeScreenshot && ann.attachment != null

                Row(
                    Modifier
                        .widthIn(min = 180.dp, max = 280.dp)
                        .raisedSurface(ControlShape, lift = 2.dp)
                        .padding(start = 8.dp, end = 4.dp, top = 6.dp, bottom = 6.dp),
                    verticalAlignment = Alignment.Top,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    if (hasShot && ann.thumbnail != null) {
                        Box(
                            Modifier
                                .size(44.dp)
                                .clip(RoundedCornerShape(8.dp))
                                .border(1.dp, extra.rule, RoundedCornerShape(8.dp)),
                        ) {
                            Image(
                                bitmap = ann.thumbnail,
                                contentDescription = tr("Annotation #{0} screenshot", idx + 1),
                                contentScale = ContentScale.Crop,
                                modifier = Modifier.fillMaxSize(),
                            )
                            Box(
                                Modifier
                                    .align(Alignment.TopEnd)
                                    .padding(2.dp)
                                    .size(16.dp)
                                    .clip(CircleShape)
                                    .background(MaterialTheme.colorScheme.surface.copy(alpha = 0.9f))
                                    .clickable { onRemoveScreenshot(ann.id) },
                                contentAlignment = Alignment.Center,
                            ) {
                                Icon(
                                    Icons.Outlined.HideImage,
                                    contentDescription = tr("Remove annotation #{0}'s screenshot", idx + 1),
                                    modifier = Modifier.size(10.dp),
                                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                        }
                    }
                    Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            Box(
                                Modifier
                                    .size(16.dp)
                                    .clip(CircleShape)
                                    .background(MaterialTheme.colorScheme.primaryContainer),
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    "${idx + 1}",
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.primary,
                                    fontWeight = FontWeight.SemiBold,
                                )
                            }
                            Icon(
                                Icons.Outlined.MyLocation,
                                contentDescription = null,
                                modifier = Modifier.size(12.dp),
                                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Text(
                                title,
                                style = MaterialTheme.typography.bodySmall,
                                fontWeight = FontWeight.Medium,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (detail.isNotEmpty()) {
                            Text(
                                detail,
                                style = Mono,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (ann.comment.isNotBlank()) {
                            Text(
                                ann.comment,
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurface.copy(alpha = 0.88f),
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (hasShot && ann.thumbnail == null) {
                            Text(
                                tr("Remove screenshot"),
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.primary,
                                modifier = Modifier.clickable { onRemoveScreenshot(ann.id) },
                            )
                        }
                    }
                    Icon(
                        Icons.Filled.Close,
                        contentDescription = tr("Delete page annotation #{0}", idx + 1),
                        modifier = Modifier
                            .size(20.dp)
                            .clickable { onRemove(ann.id) }
                            .padding(2.dp),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }
    }
}

/** Quick picker sheet opened from the session screen to jump into a node dev server preview. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun PreviewPickerSheet(
    hub: Hub,
    nodeId: String,
    online: Boolean,
    currentWorkspace: String,
    workspaces: Map<String, Workspace>,
    onDismiss: () -> Unit,
    onOpenPort: (port: Int, title: String) -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val lifecycleOwner = LocalLifecycleOwner.current
    var ports by remember(nodeId) { mutableStateOf<List<ListeningPort>>(emptyList()) }
    var loading by remember(nodeId) { mutableStateOf(true) }
    var error by remember(nodeId) { mutableStateOf<String?>(null) }
    var manualPort by remember { mutableStateOf("") }

    LaunchedEffect(nodeId, online, lifecycleOwner) {
        if (!online) {
            ports = emptyList()
            loading = false
            error = tr("Node offline")
            return@LaunchedEffect
        }
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            loading = true
            error = null
            try {
                val stream = hub.node(nodeId).ports.watchPorts()
                stream.sendAndClose(watchPortsRequest {}).getOrThrow()
                stream.responseChannel().consumeEach { res ->
                    ports = res.portsList
                    loading = false
                    error = null
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                loading = false
                error = reason(e)
            }
        }
    }

    val sorted = remember(ports, currentWorkspace) { sortListeningPorts(ports, currentWorkspace) }
    val parsedPort = manualPort.trim().toIntOrNull()?.takeIf { it in 1..65535 }

    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .imePadding()
                .padding(horizontal = 18.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(tr("Web preview"), style = MaterialTheme.typography.titleMedium)

            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                OutlinedTextField(
                    value = manualPort,
                    onValueChange = { s -> manualPort = s.filter { it.isDigit() }.take(5) },
                    placeholder = { Text(tr("Enter a port, e.g. 5173")) },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                    shape = ControlShape,
                    modifier = Modifier.weight(1f),
                )
                Button(
                    enabled = parsedPort != null,
                    shape = CircleShape,
                    onClick = { parsedPort?.let { onOpenPort(it, ":$it") } },
                ) { Text(tr("Open")) }
            }

            when {
                error != null -> Text(error!!, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                loading -> Row(
                    Modifier.fillMaxWidth().padding(vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    CircularProgressIndicator(Modifier.size(16.dp), strokeWidth = 1.6.dp)
                    Muted(tr("Scanning for dev servers…"))
                }
                sorted.isEmpty() -> Muted(tr("No dev servers are listening on this node; enter a port to open one directly."), Modifier.padding(vertical = 8.dp))
                else -> SurfaceGroup {
                    sorted.forEachIndexed { idx, p ->
                        if (idx > 0) GroupDivider(12.dp)
                        val showPort = portNamed(p)
                        val secondary = portSecondaryLabel(p, workspaces)
                        val note = listOfNotNull(
                            p.process.takeIf { it.isNotBlank() } ?: "PID ${p.pid}",
                            secondary.takeIf { it.isNotEmpty() },
                        ).joinToString(" · ")
                        GroupRow(
                            title = if (showPort) "${p.name} ${portAddress(p)}" else p.name,
                            note = note,
                            leading = { Icon(Icons.Outlined.Language, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.primary) },
                            chevron = true,
                            onClick = { onOpenPort(p.port, p.name) },
                        )
                    }
                }
            }
            Spacer(Modifier.height(8.dp))
        }
    }
}

/** A clean pill dropdown chip that picks one of an agent's models or modes. */
@Composable
fun OptionPicker(value: String, options: List<Pair<String, String>>, label: String, onChange: (String) -> Unit) {
    var open by remember { mutableStateOf(false) }
    val selectedTitle = options.firstOrNull { it.first == value }?.second ?: value.ifBlank { tr("Default {0}", label) }
    Box {
        PillChip(
            label = selectedTitle,
            onClick = { open = true },
            leading = null,
            modifier = Modifier.widthIn(max = 180.dp),
        )
        DropdownMenu(expanded = open, onDismissRequest = { open = false }) {
            for ((id, title) in options) {
                DropdownMenuItem(
                    text = { Text(title) },
                    trailingIcon = { if (id == value) TickMark(true) },
                    onClick = {
                        open = false
                        if (id != value) onChange(id)
                    },
                )
            }
        }
    }
}

/** When the limit that stopped the session's last turn resets. */
@Composable
private fun UsageLimitLine(limit: tether.node.v1.UsageLimit) {
    val now by produceState(System.currentTimeMillis(), limit) {
        while (true) {
            delay(30_000)
            value = System.currentTimeMillis()
        }
    }
    val text = when {
        !limit.hasResetTime() -> tr("Usage limit reached")
        timestampToMs(limit.resetTime) > now -> tr("Usage limit reached · resets in {0}", formatResetsIn(limit.resetTime, now))
        else -> tr("Usage limit reached · reset at {0}", formatResetsIn(limit.resetTime, now))
    }
    Text(
        text,
        Modifier.padding(horizontal = 16.dp, vertical = 4.dp),
        color = MaterialTheme.colorScheme.tertiary,
        style = MaterialTheme.typography.bodySmall,
    )
}
