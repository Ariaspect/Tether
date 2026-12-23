package io.github.kheesu.tether.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.connectrpc.getOrThrow
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import tether.hub.v1.Device
import tether.hub.v1.DeviceKind
import tether.hub.v1.NodeState
import tether.hub.v1.listDevicesRequest
import tether.hub.v1.revokeDeviceRequest
import tether.node.v1.DiscussionGraph
import tether.node.v1.DiscussionModeInfo
import tether.node.v1.NativeSession
import tether.node.v1.Skill
import tether.node.v1.createSessionRequest
import tether.node.v1.discoverNativeSessionsRequest
import tether.node.v1.importNativeSessionRequest
import tether.node.v1.listDiscussionModesRequest
import tether.node.v1.listSkillsRequest
import tether.node.v1.previewDiscussionRequest
import io.github.kheesu.tether.auth.Account
import io.github.kheesu.tether.auth.Standing
import io.github.kheesu.tether.net.Hub
import io.github.kheesu.tether.state.AppState
import io.github.kheesu.tether.state.machines
import io.github.kheesu.tether.state.Store
import io.github.kheesu.tether.tr

/** Picks a machine, a workspace and an agent, and starts a session with a first message (or imports a native CLI session). */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun NewSessionScreen(store: Store, hub: Hub, state: AppState, route: Route.NewSession, nav: Nav) {
    val online = state.nodes.filterValues { it.node.state == NodeState.NODE_STATE_ONLINE }
    val groups = state.machines().filter { m ->
        m.nodeId?.let { it in online } ?: m.workspaces.any { it.runnerNodeId in online }
    }
    var machineKey by rememberSaveable { mutableStateOf<String?>(null) }
    var runner by rememberSaveable { mutableStateOf(route.nodeId) }
    var workspace by rememberSaveable { mutableStateOf(route.workspace) }
    val machine = groups.firstOrNull { it.key == machineKey }
        ?: groups.firstOrNull { m -> m.workspaces.any { it.runnerNodeId == runner && it.workspace.name == workspace } }
        ?: groups.firstOrNull { it.nodeId == runner } ?: groups.firstOrNull()
    val workspaces = machine?.workspaces.orEmpty().filter { it.runnerNodeId in online }
    val selectedWorkspace = workspaces.firstOrNull { it.runnerNodeId == runner && it.workspace.name == workspace } ?: workspaces.firstOrNull()
    val nodeId = selectedWorkspace?.runnerNodeId ?: machine?.nodeId
    val node = nodeId?.let { state.nodes[it] }
    val chosenWorkspaceObj = selectedWorkspace?.workspace
    val chosenWorkspace = chosenWorkspaceObj?.name
    val agents = node?.agents.orEmpty().map { a ->
        if (!chosenWorkspaceObj?.target.isNullOrEmpty() && !a.remoteWorkspaces && a.unavailableReason.isEmpty()) {
            a.toBuilder().setUnavailableReason(a.remoteUnavailableReason.ifEmpty { tr("Restricted remote tools unavailable") }).build()
        } else a
    }
    var agentId by rememberSaveable { mutableStateOf<String?>(null) }
    val agent = agents.firstOrNull { it.id == agentId && it.unavailableReason.isEmpty() } ?: agents.firstOrNull { it.unavailableReason.isEmpty() }
    var model by rememberSaveable { mutableStateOf("") }
    var mode by rememberSaveable { mutableStateOf("") }
    var planMode by rememberSaveable { mutableStateOf(false) }
    var draftText by rememberSaveable { mutableStateOf("") }
    var discussionMode by rememberSaveable { mutableStateOf(false) }
    var discModes by remember(nodeId, chosenWorkspace) { mutableStateOf<List<DiscussionModeInfo>>(emptyList()) }
    var discModesLoading by remember(nodeId, chosenWorkspace) { mutableStateOf(false) }
    var discModeId by rememberSaveable { mutableStateOf("") }
    var discTitle by rememberSaveable { mutableStateOf("") }
    var discMaxRounds by rememberSaveable { mutableStateOf(3) }
    var discParticipants by remember(nodeId) { mutableStateOf<List<DraftDiscussionParticipant>>(emptyList()) }
    var discChairId by remember(nodeId) { mutableStateOf("") }
    var appliedModeId by remember(nodeId) { mutableStateOf("") }
    var previewGraph by remember(nodeId, chosenWorkspace) { mutableStateOf<DiscussionGraph?>(null) }
    var previewError by remember(nodeId, chosenWorkspace) { mutableStateOf<String?>(null) }
    var previewLoading by remember(nodeId, chosenWorkspace) { mutableStateOf(false) }
    val enabledAgentIdsKey = agents.filter { it.unavailableReason.isEmpty() }.joinToString(",") { it.id }
    val validDiscModes = remember(discModes) { discModes.filter { it.error.isEmpty() && it.hasMode() } }
    val selectedDiscMode = validDiscModes.firstOrNull { it.mode.id == discModeId }?.mode
        ?: validDiscModes.firstOrNull()?.mode
    var showImport by remember { mutableStateOf(false) }
    var skills by remember(nodeId, chosenWorkspace) { mutableStateOf<List<Skill>>(emptyList()) }
    val snackbar = LocalSnackbar.current
    val extra = LocalExtra.current
    val isClaude = !discussionMode && agent != null && isClaudeAgent(agent.id)
    val hasCustomAccent = LocalAppearanceConfig.current.customAccentHex != null
    val accent = if ((isClaude || discussionMode) && !hasCustomAccent) extra.clayEmphasized else MaterialTheme.colorScheme.primary

    LaunchedEffect(discussionMode, nodeId, chosenWorkspace) {
        if (!discussionMode) return@LaunchedEffect
        val nid = nodeId
        val ws = chosenWorkspace
        if (nid == null || ws == null) {
            discModes = emptyList()
            return@LaunchedEffect
        }
        discModes = emptyList()
        discModesLoading = true
        try {
            discModes = hub.node(nid).sessions
                .listDiscussionModes(listDiscussionModesRequest { this.workspace = ws })
                .getOrThrow()
                .modesList
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            discModes = emptyList()
            snackbar.showSnackbar(tr("Couldn't load discussion modes: {0}", reason(e)))
        } finally {
            discModesLoading = false
        }
    }

    LaunchedEffect(selectedDiscMode, nodeId, enabledAgentIdsKey) {
        val m = selectedDiscMode
        if (m == null) {
            discParticipants = emptyList()
            discChairId = ""
            appliedModeId = ""
            return@LaunchedEffect
        }
        if (discModeId != m.id) discModeId = m.id
        val validIds = if (enabledAgentIdsKey.isEmpty()) emptySet() else enabledAgentIdsKey.split(",").toSet()
        val validRoleIds = m.rolesList.mapTo(HashSet()) { it.id }
        val needsReset = appliedModeId != m.id ||
            discParticipants.size < 2 ||
            discParticipants.any { it.agent.isEmpty() || it.agent !in validIds || it.role !in validRoleIds }
        if (needsReset) {
            val fresh = defaultDiscussionParticipants(m, agents)
            discParticipants = fresh
            discChairId = defaultDiscussionChairId(m, fresh)
            discMaxRounds = m.defaults.maxRounds
            appliedModeId = m.id
        }
    }

    // Debounce PreviewDiscussion requests by 400ms while preserving the previous graph during loads.
    LaunchedEffect(
        discussionMode,
        nodeId,
        chosenWorkspace,
        selectedDiscMode?.id,
        discMaxRounds,
        discChairId,
        discParticipants,
    ) {
        if (!discussionMode) return@LaunchedEffect
        val nid = nodeId
        val ws = chosenWorkspace
        val modeObj = selectedDiscMode
        if (nid == null || ws == null || modeObj == null || discParticipants.isEmpty()) {
            previewGraph = null
            previewError = null
            previewLoading = false
            return@LaunchedEffect
        }
        previewLoading = true
        delay(400L)
        try {
            val res = hub.node(nid).sessions.previewDiscussion(
                previewDiscussionRequest {
                    this.workspace = ws
                    this.discussion = buildDiscussionConfig(modeObj.id, discMaxRounds, discChairId, discParticipants)
                },
            ).getOrThrow()
            previewGraph = res.graph
            previewError = null
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            previewError = reason(e)
        } finally {
            previewLoading = false
        }
    }

    LaunchedEffect(nodeId, chosenWorkspace) {
        val nid = nodeId
        val ws = chosenWorkspace
        if (nid == null || ws == null) {
            skills = emptyList()
            return@LaunchedEffect
        }
        skills = runCatching {
            hub.node(nid).sessions.listSkills(listSkillsRequest { this.workspace = ws }).getOrThrow().skillsList
        }.getOrDefault(emptyList())
    }

    val slashMenuItems = remember(agent?.commandsList, skills) {
        mergeSlashMenuItems(emptyList(), agent?.commandsList.orEmpty(), skills)
    }

    Column(
        Modifier
            .fillMaxSize()
            .background(MaterialTheme.colorScheme.background)
            .statusBarsPadding()
            .imePadding(),
    ) {
        // Clean floating top bar
        Row(
            Modifier
                .fillMaxWidth()
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            RoundIconBtn(
                icon = Icons.AutoMirrored.Filled.ArrowBack,
                contentDescription = tr("Back"),
                onClick = nav::back,
                size = 40.dp,
            )
            Text(tr("New session"), style = MaterialTheme.typography.titleMedium, modifier = Modifier.weight(1f))
            if (nodeId != null && node != null) {
                PillChip(
                    label = tr("Find existing sessions"),
                    onClick = { showImport = true },
                    containerColor = extra.raised,
                    borderColor = extra.ring,
                )
            }
        }

        LazyColumn(
            Modifier.weight(1f),
            contentPadding = PaddingValues(horizontal = 16.dp, vertical = 4.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            // Mode switcher: Single Agent vs Discussion Room
            item(key = "session-kind") {
                SegmentedPill(
                    options = listOf("single" to tr("Single agent"), "discussion" to tr("Discussion room")),
                    selected = if (discussionMode) "discussion" else "single",
                    onSelect = { discussionMode = (it == "discussion") },
                    modifier = Modifier.fillMaxWidth().padding(vertical = 4.dp),
                    height = 40.dp,
                )
            }

            // Selected agent hero preview (single-agent mode)
            if (!discussionMode && agent != null) {
                item(key = "hero") {
                    Row(
                        Modifier
                            .fillMaxWidth()
                            .padding(vertical = 8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Box(
                            Modifier
                                .size(48.dp)
                                .raisedSurface(RoundedCornerShape(16.dp), lift = 4.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            if (isClaude) Clawd("stretch", unit = ClawdSize.Mark)
                            else AgentBrandIcon(agent.id, size = 28.dp)
                        }
                        Column(Modifier.weight(1f)) {
                            Text(
                                tr("Start with {0}", agentProductName(agent.id, agent.title)),
                                style = MaterialTheme.typography.titleMedium,
                            )
                            val sub = listOfNotNull(
                                node?.node?.title,
                                chosenWorkspaceObj?.title,
                                chosenWorkspaceObj?.remoteHost()?.takeIf { it.isNotEmpty() }?.let { tr("files on {0}", it) },
                            ).joinToString(" · ")
                            if (sub.isNotBlank()) Muted(sub)
                        }
                    }
                }
            }

            if (discussionMode) {
                item(key = "discussion-setup") {
                    DiscussionSetupSection(
                        agents = agents,
                        hasWorkspace = chosenWorkspace != null,
                        modes = discModes,
                        modesLoading = discModesLoading,
                        selectedMode = selectedDiscMode,
                        title = discTitle,
                        maxRounds = discMaxRounds,
                        chairId = discChairId,
                        participants = discParticipants,
                        previewGraph = previewGraph,
                        previewError = previewError,
                        previewLoading = previewLoading,
                        onSelectMode = { nextMode ->
                            discModeId = nextMode.id
                            appliedModeId = nextMode.id
                            discMaxRounds = nextMode.defaults.maxRounds
                            val fresh = defaultDiscussionParticipants(nextMode, agents)
                            discParticipants = fresh
                            discChairId = defaultDiscussionChairId(nextMode, fresh)
                        },
                        onAuthorMode = {
                            discussionMode = false
                            draftText = AUTHOR_MODE_PROMPT
                        },
                        onEditMode = { info ->
                            discussionMode = false
                            draftText = editDiscussionModePrompt(
                                modeId = info.mode.id,
                                isBuiltin = info.source == "builtin",
                            )
                        },
                        onTitleChange = { discTitle = it },
                        onMaxRoundsChange = { discMaxRounds = it },
                        onChairChange = { discChairId = it },
                        onParticipantsChange = { discParticipants = it },
                    )
                }
            } else {
                // Agent selector with real brand icons & proper product names
                item(key = "agents-label") { SectionHeading(tr("AI agent"), Modifier.padding(start = 0.dp)) }
                item(key = "agents-list") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        for (a in agents) {
                            val selected = a.id == agent?.id
                            val available = a.unavailableReason.isEmpty()
                            val border = when {
                                selected && isClaudeAgent(a.id) -> extra.clay
                                selected -> MaterialTheme.colorScheme.primary
                                else -> extra.ring
                            }
                            val bg = when {
                                selected && isClaudeAgent(a.id) -> extra.clay.copy(alpha = 0.14f)
                                selected -> MaterialTheme.colorScheme.primaryContainer
                                else -> extra.raised
                            }
                            Row(
                                Modifier
                                    .clip(RoundedCornerShape(14.dp))
                                    .background(bg)
                                    .border(if (selected) 1.5.dp else 1.dp, border, RoundedCornerShape(14.dp))
                                    .clickable(enabled = available) {
                                        agentId = a.id
                                        model = ""
                                        mode = ""
                                        planMode = false
                                    }
                                    .padding(horizontal = 12.dp, vertical = 9.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                            ) {
                                AgentBrandIcon(a.id, size = 19.dp)
                                Text(
                                    text = if (!available && a.remoteUnavailableReason.isNotEmpty() && !chosenWorkspaceObj?.target.isNullOrEmpty()) a.unavailableReason else agentProductName(a.id, a.title),
                                    style = MaterialTheme.typography.labelLarge,
                                    fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
                                    color = if (available) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.45f),
                                )
                            }
                        }
                    }
                }
            }

            // Machine selector
            if (online.isNotEmpty()) {
                item(key = "nodes-label") { SectionHeading(tr("Machines"), Modifier.padding(start = 0.dp)) }
                item(key = "nodes-list") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        for (group in groups) {
                            val selected = group.key == machine?.key
                            PillChip(
                                label = group.nodeId?.let { state.nodes[it]?.node?.title } ?: group.key.removePrefix("ssh:"),
                                onClick = { machineKey = group.key; runner = group.nodeId; workspace = null; agentId = null },
                                leading = { Dot(extra.success, 7.dp) },
                                textColor = if (selected) MaterialTheme.colorScheme.onPrimaryContainer else MaterialTheme.colorScheme.onSurface,
                                containerColor = if (selected) MaterialTheme.colorScheme.primaryContainer else extra.raised,
                                borderColor = if (selected) MaterialTheme.colorScheme.primary else extra.ring,
                            )
                        }
                    }
                }
            }

            // Workspaces grouped card
            item(key = "ws-label") { SectionHeading(tr("Workspaces"), Modifier.padding(start = 0.dp)) }
            if (workspaces.isNotEmpty()) {
                item(key = "ws-group") {
                    SurfaceGroup {
                        workspaces.forEachIndexed { idx, entry ->
                            val ws = entry.workspace
                            if (idx > 0) GroupDivider()
                            GroupRow(
                                title = if (ws.target.isEmpty()) ws.title else ws.title + " · " + state.nodes.getValue(entry.runnerNodeId).node.title,
                                note = if (ws.hostUnreachable()) tr("{0} can't be reached: {1}", ws.remoteHost().ifEmpty { ws.target }, ws.targetStatus.error) else ws.location(),
                                trailing = { TickMark(entry == selectedWorkspace, tint = accent) },
                                onClick = { runner = entry.runnerNodeId; workspace = ws.name; agentId = null },
                            )
                        }
                    }
                }
            } else if (node != null) {
                item(key = "ws-empty") {
                    Muted(tr("This machine has no workspaces yet; add a directory in the web panel."), Modifier.padding(vertical = 4.dp))
                }
            }

            if (!discussionMode && agent?.supportsPlan == true) {
                item(key = "plan-group") {
                    Spacer(Modifier.height(8.dp))
                    SurfaceGroup {
                        GroupRow(
                            title = tr("Plan mode"),
                            note = tr("Writes a plan first and changes code only after you confirm it"),
                            trailing = { GroupSwitch(checked = planMode, onCheckedChange = { planMode = it }, accent = accent) },
                            onClick = { planMode = !planMode },
                        )
                    }
                }
            }
            item { Spacer(Modifier.height(12.dp)) }
        }

        val discError = when {
            selectedDiscMode == null -> if (discModesLoading) tr("Loading discussion modes…") else tr("No discussion modes available")
            else -> validateDiscussionParticipants(selectedDiscMode, discParticipants)
        }
        val canStartDiscussion = discussionMode && chosenWorkspace != null && selectedDiscMode != null && discError == null
        Composer(
            placeholder = when {
                discussionMode -> discError ?: tr("Enter a discussion topic to start \"{0}\"…", selectedDiscMode!!.title)
                agent != null -> tr("Ask {0} to do something… (type / for commands)", agentProductName(agent.id, agent.title))
                else -> tr("Choose a workspace and agent to start…")
            },
            running = false,
            text = draftText,
            onTextChange = { draftText = it },
            accentColor = accent,
            commands = if (discussionMode) emptyList() else slashMenuItems,
            enabled = if (discussionMode) canStartDiscussion else (agent != null && chosenWorkspace != null),
            hub = hub,
            nodeId = nodeId,
            onSend = { text, attachments ->
                try {
                    val targetNode = nodeId!!
                    val created = if (discussionMode) {
                        val modeObj = selectedDiscMode!!
                        hub.node(targetNode).sessions.createSession(createSessionRequest {
                            this.workspace = chosenWorkspace!!
                            this.agent = DISCUSSION_AGENT_ID
                            this.title = discTitle.trim()
                            this.text = text
                            this.attachments += attachments
                            this.discussion = buildDiscussionConfig(modeObj.id, discMaxRounds, discChairId, discParticipants)
                        }).getOrThrow().session
                    } else {
                        hub.node(targetNode).sessions.createSession(createSessionRequest {
                            this.workspace = chosenWorkspace!!
                            this.agent = agent!!.id
                            this.model = model
                            this.mode = mode
                            if (agent.supportsPlan) this.plan = planMode
                            this.text = text
                            this.attachments += attachments
                        }).getOrThrow().session
                    }
                    store.putSession(targetNode, created)
                    nav.replace(Route.Session(targetNode, created.name))
                    true
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    snackbar.showSnackbar(tr("Couldn't start the session: {0}", reason(e)))
                    false
                }
            },
            onStop = {},
        ) {
            if (discussionMode) {
                selectedDiscMode?.let { modeObj ->
                    val writableSuffix = if (discussionModeCanEdit(modeObj)) tr(" · can write") else ""
                    PillChip(
                        label = tr("{0} · {1}{2} · at most {3} rounds", modeObj.title, discParticipants.size, writableSuffix, discMaxRounds),
                        onClick = {},
                        textColor = extra.clayEmphasized,
                        containerColor = extra.clay.copy(alpha = 0.12f),
                        borderColor = extra.clay.copy(alpha = 0.30f),
                    )
                }
            } else if (agent != null) {
                if (agent.modelsCount > 0) {
                    val visibleModels = agent.modelsList.filter { !it.hidden || it.id == model }
                    OptionPicker(
                        value = model.ifBlank { agent.defaultModel },
                        options = visibleModels.map { it.id to it.title },
                        label = tr("Model"),
                    ) { model = it }
                }
                if (agent.modesCount > 0) {
                    OptionPicker(
                        value = mode.ifBlank { agent.defaultMode },
                        options = agent.modesList.map { it.id to it.title },
                        label = tr("Mode"),
                    ) { mode = it }
                }
            }
        }
    }

    if (showImport && nodeId != null && node != null) {
        ImportNativeBottomSheet(
            store = store,
            hub = hub,
            nodeId = nodeId!!,
            workspaceName = chosenWorkspace.orEmpty(),
            onDismiss = { showImport = false },
            onImported = { sessionName ->
                showImport = false
                nav.replace(Route.Session(nodeId!!, sessionName))
            },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ImportNativeBottomSheet(
    store: Store,
    hub: Hub,
    nodeId: String,
    workspaceName: String,
    onDismiss: () -> Unit,
    onImported: (sessionName: String) -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val attempt = rememberAttempt()
    var list by remember { mutableStateOf<List<NativeSession>>(emptyList()) }
    var loading by remember { mutableStateOf(true) }
    var busyKey by remember { mutableStateOf<String?>(null) }
    var cloud by remember { mutableStateOf(false) }
    var query by remember { mutableStateOf("") }
    var scanId by remember { mutableIntStateOf(0) }
    val showCloud = cloud && workspaceName.isNotEmpty()
    val needle = query.trim()
    val visible = remember(list, needle) {
        if (needle.isEmpty()) list else list.filter { ns ->
            listOf(ns.title, ns.nativeId, ns.workspacePath).any { it.contains(needle, ignoreCase = true) }
        }
    }

    fun scan() {
        val id = ++scanId
        val fromCloud = cloud && workspaceName.isNotEmpty()
        loading = true
        attempt(tr("Couldn't scan native sessions")) {
            try {
                val found = hub.node(nodeId).sessions.discoverNativeSessions(
                    discoverNativeSessionsRequest {
                        workspace = workspaceName
                        codexCloud = fromCloud
                        allLocalCodex = !fromCloud
                    },
                ).getOrThrow().sessionsList
                if (id == scanId) list = found
            } finally {
                if (id == scanId) loading = false
            }
        }
    }

    LaunchedEffect(nodeId, workspaceName) {
        list = emptyList()
        scan()
    }

    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = 16.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween, modifier = Modifier.fillMaxWidth()) {
                Column(Modifier.weight(1f)) {
                    Text(tr("Find existing sessions"), style = MaterialTheme.typography.titleMedium)
                    Muted(if (showCloud) tr("Browse Cloud threads from the ChatGPT account signed in on this node. Follow-ups run in the original Cloud environment.") else tr("Find Codex sessions across this node. Importing one registers its original workspace if needed."))
                }
                IconButton(onClick = ::scan, enabled = !loading) {
                    Icon(Icons.Filled.Refresh, contentDescription = tr("Scan again"))
                }
            }

            if (workspaceName.isNotEmpty()) Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                listOf(false, true).forEach { fromCloud ->
                    FilterChip(
                        selected = showCloud == fromCloud,
                        enabled = busyKey == null,
                        label = { Text(if (fromCloud) tr("Codex Cloud") else tr("Local CLI sessions")) },
                        onClick = {
                            if (cloud != fromCloud) {
                                cloud = fromCloud
                                list = emptyList()
                                query = ""
                                scan()
                            }
                        },
                    )
                }
            }

            OutlinedTextField(
                value = query,
                onValueChange = { query = it },
                label = { Text(tr("Search by title, session ID, or path")) },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
            )

            if (loading && list.isEmpty()) {
                Box(Modifier.fillMaxWidth().height(120.dp), contentAlignment = Alignment.Center) {
                    Clawd("walk", unit = ClawdSize.Inline)
                }
            } else if (visible.isEmpty()) {
                Muted(when {
                    needle.isNotEmpty() -> tr("No sessions match your search.")
                    showCloud -> tr("No Codex Cloud threads found.")
                    else -> tr("No native agent sessions found.")
                }, Modifier.padding(vertical = 24.dp))
            } else {
                LazyColumn(
                    Modifier.fillMaxWidth().height(360.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    items(visible, key = { "${it.agent}:${it.nativeId}" }) { ns ->
                        val key = "${ns.agent}:${ns.nativeId}"
                        val busy = busyKey == key
                        Row(
                            Modifier
                                .fillMaxWidth()
                                .raisedSurface(CardShape, lift = 2.dp)
                                .padding(12.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            AgentBrandIcon(ns.agent, 20.dp)
                            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                Text(
                                    ns.title.ifBlank { ns.nativeId },
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                    style = MaterialTheme.typography.bodyMedium,
                                    fontWeight = FontWeight.Medium,
                                )
                                val meta = buildList {
                                    add(agentProductName(ns.agent))
                                    if (ns.turnCount > 0) add(tr("{0} turns", ns.turnCount))
                                    if (ns.sizeBytes > 0) add(formatBytes(ns.sizeBytes))
                                    if (ns.workspacePath.isNotBlank()) add(ns.workspacePath)
                                    if (ns.activeWrite) add(if (ns.codexCloud) tr("Running") else tr("Writing"))
                                    if (ns.alreadyImported) add(if (ns.codexCloud) tr("Connected") else tr("Imported"))
                                }.joinToString(" · ")
                                Muted(meta)
                            }
                            Button(
                                enabled = !busy,
                                shape = CircleShape,
                                onClick = {
                                    busyKey = key
                                    attempt(if (ns.alreadyImported) tr("Sync failed") else tr("Import failed")) {
                                        try {
                                            val res = hub.node(nodeId).sessions.importNativeSession(
                                                importNativeSessionRequest {
                                                    workspace = workspaceName
                                                    agent = ns.agent
                                                    nativeId = ns.nativeId
                                                    refresh = ns.alreadyImported && !ns.codexCloud
                                                    codexCloud = ns.codexCloud
                                                    autoWorkspace = ns.agent == "codex" && !ns.codexCloud
                                                },
                                            ).getOrThrow()
                                            store.putSession(nodeId, res.session)
                                            onImported(res.session.name)
                                        } finally {
                                            busyKey = null
                                        }
                                    }
                                },
                            ) {
                                Text(when {
                                    busy -> "…"
                                    ns.codexCloud && ns.alreadyImported -> tr("Open")
                                    ns.codexCloud -> tr("Connect Cloud thread")
                                    ns.alreadyImported -> tr("Sync")
                                    else -> tr("Import")
                                })
                            }
                        }
                    }
                }
            }
            Spacer(Modifier.height(8.dp))
        }
    }
}

/** The devices that may sign in, and this one's sign-out. */
@Composable
fun DevicesScreen(account: Account, standing: Standing.SignedIn, nav: Nav) {
    val entries by account.entries.collectAsStateWithLifecycle()
    val currentEntry by account.currentEntry.collectAsStateWithLifecycle()
    val devices = remember { mutableStateListOf<Device>() }
    val attempt = rememberAttempt()
    val scope = rememberCoroutineScope()
    fun load() = attempt(tr("Couldn't read devices")) {
        val list = standing.hub.devices.listDevices(listDevicesRequest {}).getOrThrow().devicesList
        devices.clear()
        devices.addAll(list)
    }
    LaunchedEffect(Unit) { load() }

    Column(
        Modifier
            .fillMaxSize()
            .background(MaterialTheme.colorScheme.background)
            .statusBarsPadding()
            .navigationBarsPadding(),
    ) {
        Row(
            Modifier
                .fillMaxWidth()
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            RoundIconBtn(
                icon = Icons.AutoMirrored.Filled.ArrowBack,
                contentDescription = tr("Back"),
                onClick = nav::back,
                size = 40.dp,
            )
            Text(tr("Devices and sign-in"), style = MaterialTheme.typography.titleMedium, modifier = Modifier.weight(1f))
        }

        LazyColumn(
            Modifier.weight(1f),
            contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            item(key = "entries-header") {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(
                        tr("Entry"),
                        style = MaterialTheme.typography.titleSmall,
                        fontWeight = FontWeight.SemiBold,
                        color = MaterialTheme.colorScheme.onSurface,
                    )
                    Muted(tr("An entry is a machine running the hub. With several entries, when the current one can't be reached the next is used automatically; sessions and sign-ins are unaffected."))
                }
            }
            item(key = "entries-list") {
                SurfaceGroup {
                    entries.forEachIndexed { idx, e ->
                        if (idx > 0) GroupDivider()
                        val unlisted = e.id.isEmpty()
                        val isCurrent = e.key == currentEntry?.key
                        GroupRow(
                            title = if (unlisted) tr("Current entry") else e.title,
                            note = if (unlisted) tr("{0} · no public address set", e.origin) else e.origin,
                            trailing = if (isCurrent) {
                                {
                                    Text(
                                        tr("Current connection"),
                                        style = MaterialTheme.typography.labelSmall,
                                        color = MaterialTheme.colorScheme.primary,
                                        modifier = Modifier
                                            .clip(CircleShape)
                                            .background(MaterialTheme.colorScheme.primaryContainer)
                                            .padding(horizontal = 8.dp, vertical = 2.dp),
                                    )
                                }
                            } else {
                                null
                            },
                        )
                    }
                }
            }
            item(key = "devices-header") {
                Column(
                    Modifier.padding(top = 4.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Text(
                        tr("Authorized devices"),
                        style = MaterialTheme.typography.titleSmall,
                        fontWeight = FontWeight.SemiBold,
                        color = MaterialTheme.colorScheme.onSurface,
                    )
                    Muted(tr("These devices work with every entry of this hub."))
                }
            }
            if (devices.isNotEmpty()) {
                item {
                    SurfaceGroup {
                        devices.forEachIndexed { idx, d ->
                            if (idx > 0) GroupDivider()
                            val isCurrent = d.name == standing.device
                            GroupRow(
                                title = if (isCurrent) tr("{0} (this device)", d.title) else d.title,
                                note = tr("{0} · last used {1}", if (d.kind == DeviceKind.DEVICE_KIND_PASSKEY) "Passkey" else tr("Device key"), ago(d.lastSeenTime)),
                                trailing = {
                                    TextButton(onClick = {
                                        attempt(tr("Couldn't remove the device")) {
                                            standing.hub.devices.revokeDevice(revokeDeviceRequest { name = d.name }).getOrThrow()
                                            if (isCurrent) account.forget() else load()
                                        }
                                    }) { Text(tr("Remove"), color = MaterialTheme.colorScheme.error) }
                                },
                            )
                        }
                    }
                }
            }
            item {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedButton(
                        onClick = { scope.launch { account.logout() } },
                        shape = CircleShape,
                        modifier = Modifier.fillMaxWidth(),
                    ) { Text(tr("Sign out")) }
                    Muted(tr("After signing out, sign in again with your fingerprint or screen lock. Entries of the same hub switch automatically; to connect to a different, separate hub, remove this device first."))
                }
            }
        }
    }
}
