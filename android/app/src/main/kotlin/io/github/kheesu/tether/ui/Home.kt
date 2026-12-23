package io.github.kheesu.tether.ui

import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.KeyboardArrowRight
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Home
import androidx.compose.material.icons.filled.KeyboardArrowDown
import androidx.compose.material.icons.filled.Search
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.outlined.Description
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SnackbarDuration
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.material3.pulltorefresh.rememberPullToRefreshState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import com.connectrpc.getOrThrow
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import tether.hub.v1.EnrollmentRole
import tether.hub.v1.NodeEnrollment
import tether.hub.v1.NodeState
import tether.hub.v1.Pairing
import tether.hub.v1.decideNodeEnrollmentRequest
import tether.hub.v1.decidePairingRequest
import tether.node.v1.Item
import tether.node.v1.PromptKind
import tether.node.v1.PromptState
import tether.node.v1.Session
import tether.node.v1.SessionState
import io.github.kheesu.tether.TetherApp
import io.github.kheesu.tether.auth.Standing
import io.github.kheesu.tether.state.AggregateStatus
import io.github.kheesu.tether.state.AppState
import io.github.kheesu.tether.state.machines
import io.github.kheesu.tether.state.NodeData
import io.github.kheesu.tether.state.Store
import io.github.kheesu.tether.state.Stream
import io.github.kheesu.tether.state.aggregateSessionStatus
import io.github.kheesu.tether.state.elapsedTurnSeconds
import io.github.kheesu.tether.state.formatLiveDuration
import io.github.kheesu.tether.state.isUnseenCompletion
import io.github.kheesu.tether.state.timelineKey
import io.github.kheesu.tether.tr

enum class UsageTab { USAGE, SERVERS }

sealed interface Route {
    data object Home : Route
    data class Session(val nodeId: String, val name: String) : Route
    data class NewSession(val nodeId: String?, val workspace: String?) : Route
    data class WorkspaceTools(
        val nodeId: String,
        val workspace: String,
        val workspaceTitle: String,
        val initialTab: WorkspaceToolTab = WorkspaceToolTab.DIFF,
        val initialFilePath: String? = null,
    ) : Route
    data class Knowledge(
        val nodeId: String,
        val workspace: String,
        val workspaceTitle: String,
        val sessionName: String? = null,
        val initialTab: KnowledgeTab = KnowledgeTab.NOTES,
        val initialItemName: String? = null,
    ) : Route
    data class Preview(
        val nodeId: String,
        val sessionName: String,
        val port: Int,
        val title: String = "",
    ) : Route
    data object Settings : Route
    data object About : Route
    data object Devices : Route
    data class Usage(val tab: UsageTab = UsageTab.USAGE, val initialNodeId: String? = null) : Route
}

/** Moves between screens; back returns to the previous one. */
class Nav(private val stack: MutableList<Route>) {
    val current get() = stack.last()
    val canGoBack get() = stack.size > 1
    fun push(route: Route) = stack.add(route)
    fun back() {
        if (stack.size > 1) stack.removeAt(stack.lastIndex)
    }
    fun replace(route: Route) {
        stack[stack.lastIndex] = route
    }
    fun popToHome() {
        while (stack.size > 1) stack.removeAt(stack.lastIndex)
    }
}

private enum class HomeViewMode { STATUS, MACHINE }

/** The signed-in app, on the store the ConnectionService keeps in step with the hub. */
@Composable
fun SignedInApp(app: TetherApp, standing: Standing.SignedIn, store: Store) {
    val account = app.account
    val state by store.state.collectAsStateWithLifecycle()
    val seenRevs by app.seen.revs.collectAsStateWithLifecycle()
    val updateState by app.updater.state.collectAsStateWithLifecycle()
    LaunchedEffect(Unit) { app.updater.checkOnStartup() }
    val stack = remember { mutableStateListOf<Route>(Route.Home) }
    val nav = remember(stack) { Nav(stack) }
    val opening by app.opening.collectAsStateWithLifecycle()
    LaunchedEffect(opening) {
        opening?.let { (nodeId, session) ->
            if (nav.current != Route.Session(nodeId, session)) nav.push(Route.Session(nodeId, session))
            app.opening.value = null
        }
    }
    val snackbar = remember { SnackbarHostState() }
    DisposableEffect(standing.hub) {
        onDispose { standing.hub.previewForwarder.closeAll() }
    }
    val lifecycle = LocalLifecycleOwner.current
    LaunchedEffect(store, lifecycle) {
        lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            store.entrySwitched.collect { entry ->
                snackbar.showSnackbar(
                    tr("Switched to entry \"{0}\"", entry.title.ifBlank { entry.origin }),
                    duration = SnackbarDuration.Short,
                )
            }
        }
    }
    var showAppearance by remember { mutableStateOf(false) }
    BackHandler(nav.canGoBack && !showAppearance) { nav.back() }
    BackHandler(showAppearance) { showAppearance = false }

    CompositionLocalProvider(
        LocalSnackbar provides snackbar,
        LocalSeenStore provides app.seen,
        LocalSeenRevs provides seenRevs,
        LocalOpenAppearance provides { showAppearance = true },
    ) {
        Box(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.background)) {
            when (val route = nav.current) {
                Route.Home -> HomeScreen(store, state, standing, updateState.badgeVersion != null, nav)
                is Route.Session -> key(route.nodeId, route.name) {
                    SessionScreen(store, standing.hub, state, route.nodeId, route.name, nav)
                }
                is Route.NewSession -> key(route.nodeId, route.workspace) {
                    NewSessionScreen(store, standing.hub, state, route, nav)
                }
                is Route.WorkspaceTools -> key(route.nodeId, route.workspace, route.initialTab, route.initialFilePath) {
                    WorkspaceToolsScreen(standing.hub, route, nav)
                }
                is Route.Knowledge -> key(route.nodeId, route.workspace, route.sessionName, route.initialTab, route.initialItemName) {
                    KnowledgeScreen(store, standing.hub, state, route, app.scope, nav)
                }
                is Route.Preview -> key(route.nodeId, route.sessionName, route.port) {
                    PreviewScreen(store, standing.hub, state, route, nav)
                }
                Route.Settings -> SettingsScreen(account, state, app.updater, nav)
                Route.About -> AboutUpdateScreen(account, state, app.updater, nav)
                Route.Devices -> DevicesScreen(account, standing, nav)
                is Route.Usage -> UsageScreen(standing.hub, state, route, nav)
            }
            AppearanceSheet(visible = showAppearance, onDismiss = { showAppearance = false })
            SnackbarHost(snackbar, Modifier.align(Alignment.BottomCenter).navigationBarsPadding().imePadding())
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun HomeScreen(
    store: Store,
    state: AppState,
    standing: Standing.SignedIn,
    hasUpdateBadge: Boolean,
    nav: Nav,
) {
    val extra = LocalExtra.current
    val scope = rememberCoroutineScope()
    var refreshing by remember { mutableStateOf(false) }
    val onlineCount = state.nodes.values.count { it.node.state == NodeState.NODE_STATE_ONLINE }
    val totalCount = state.nodes.size

    Box(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.background)) {
        Column(Modifier.fillMaxSize().statusBarsPadding()) {
            // Top bar: brand mark, live node count, Usage & Devices pills
            Row(
                Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Logo(26.dp)
                Column(Modifier.weight(1f)) {
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(5.dp)) {
                        Text("Tether", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.Bold)
                    }
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(5.dp),
                        modifier = if (totalCount > 0) {
                            Modifier
                                .clip(RoundedCornerShape(6.dp))
                                .clickable { nav.push(Route.Usage(UsageTab.SERVERS)) }
                                .padding(end = 4.dp)
                        } else {
                            Modifier
                        },
                    ) {
                        StreamDot(state.stream)
                        Text(
                            if (totalCount > 0) tr("{0}/{1} machines online", onlineCount, totalCount) else when (state.stream) {
                                Stream.LIVE -> tr("Connected")
                                Stream.CONNECTING -> tr("Connecting…")
                                Stream.RECONNECTING -> tr("Reconnecting…")
                            },
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        if (totalCount > 0) {
                            Icon(
                                Icons.AutoMirrored.Filled.KeyboardArrowRight,
                                contentDescription = tr("View server overview"),
                                modifier = Modifier.size(13.dp),
                                tint = MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.75f),
                            )
                        }
                    }
                }
                val openAppearance = LocalOpenAppearance.current
                PillChip(
                    label = tr("Appearance"),
                    onClick = openAppearance,
                    leading = { Dot(MaterialTheme.colorScheme.primary, 8.dp) },
                    containerColor = extra.raised,
                    borderColor = extra.ring,
                )
                PillChip(
                    label = tr("Usage"),
                    onClick = { nav.push(Route.Usage()) },
                    containerColor = extra.raised,
                    borderColor = extra.ring,
                )
                Box {
                    RoundIconBtn(
                        icon = Icons.Filled.Settings,
                        contentDescription = tr("Settings"),
                        onClick = { nav.push(Route.Settings) },
                        size = 38.dp,
                        iconSize = 18.dp,
                    )
                    if (hasUpdateBadge) {
                        Box(
                            Modifier
                                .align(Alignment.TopEnd)
                                .padding(top = 3.dp, end = 3.dp)
                                .size(9.dp)
                                .clip(CircleShape)
                                .background(extra.clay)
                                .border(1.5.dp, extra.raised, CircleShape),
                        )
                    }
                }
            }

            // Sessions pane with pull-to-refresh animated Clawd crab
            val pullState = rememberPullToRefreshState()
            PullToRefreshBox(
                isRefreshing = refreshing,
                onRefresh = {
                    if (!refreshing) {
                        refreshing = true
                        scope.launch {
                            runCatching { store.refresh() }
                            refreshing = false
                        }
                    }
                },
                state = pullState,
                modifier = Modifier.weight(1f).fillMaxWidth(),
                indicator = {
                    if (refreshing || pullState.distanceFraction > 0.08f) {
                        Box(
                            Modifier
                                .align(Alignment.TopCenter)
                                .padding(top = 8.dp)
                                .raisedSurface(CircleShape, lift = 6.dp)
                                .padding(horizontal = 14.dp, vertical = 8.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                Clawd("walk", unit = ClawdSize.Mark)
                                Text(
                                    if (refreshing) tr("Syncing…") else tr("Release to refresh"),
                                    style = MaterialTheme.typography.labelMedium,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                        }
                    }
                },
            ) {
                SessionsPane(
                    state = state,
                    standing = standing,
                    drawer = false,
                    currentNodeId = null,
                    currentSessionName = null,
                    onOpenSession = { nid, name -> nav.push(Route.Session(nid, name)) },
                    onNewSession = { nid, ws -> nav.push(Route.NewSession(nid, ws)) },
                    onOpenKnowledge = { nid, ws, title ->
                        nav.push(Route.Knowledge(nid, ws, title))
                    },
                    onOpenWorkspace = { nid, ws, title ->
                        nav.push(Route.WorkspaceTools(nid, ws, title, WorkspaceToolTab.FILES))
                    },
                    onOpenServer = { nid ->
                        nav.push(Route.Usage(UsageTab.SERVERS, initialNodeId = nid))
                    },
                )
            }
        }

        // Floating sleek circular "+" FAB with pressFeel
        val fabSrc = remember { MutableInteractionSource() }
        Box(
            Modifier
                .align(Alignment.BottomEnd)
                .navigationBarsPadding()
                .padding(end = 18.dp, bottom = 18.dp)
                .pressFeel(fabSrc, HapticFeedbackType.TextHandleMove, 0.92f)
                .shadow(elevation = 10.dp, shape = CircleShape, ambientColor = Color.Black.copy(alpha = 0.25f))
                .size(56.dp)
                .clip(CircleShape)
                .background(MaterialTheme.colorScheme.primary)
                .clickable(interactionSource = fabSrc, indication = null) { nav.push(Route.NewSession(null, null)) }
                .semantics { contentDescription = tr("New session") },
            contentAlignment = Alignment.Center,
        ) {
            Icon(Icons.Filled.Add, contentDescription = null, tint = MaterialTheme.colorScheme.onPrimary, modifier = Modifier.size(26.dp))
        }
    }
}

/**
 * Slide-out left session switcher drawer embedded inside [SessionScreen], matching ccd-android's `SessionDrawer`.
 */
@Composable
fun SessionDrawer(
    open: Boolean,
    state: AppState,
    currentNodeId: String,
    currentSessionName: String,
    onDismiss: () -> Unit,
    onOpenSession: (nodeId: String, sessionName: String) -> Unit,
    onNewSession: (nodeId: String?, workspace: String?) -> Unit,
    onGoHome: () -> Unit,
    onOpenUsage: () -> Unit,
) {
    val extra = LocalExtra.current
    BackHandler(enabled = open, onBack = onDismiss)

    AnimatedVisibility(visible = open, enter = fadeIn(tween(200)), exit = fadeOut(tween(180))) {
        Box(
            Modifier
                .fillMaxSize()
                .background(Color.Black.copy(alpha = if (extra.isDark) 0.56f else 0.34f))
                .clickable(plainInteraction(), null, onClick = onDismiss),
        )
    }

    BoxWithConstraints(Modifier.fillMaxSize()) {
        val drawerWidth = minOf(maxWidth * 0.85f, 348.dp)
        AnimatedVisibility(
            visible = open,
            enter = slideInHorizontally(tween(260, easing = EaseSnap)) { -it },
            exit = slideOutHorizontally(tween(200, easing = EaseOut)) { -it },
        ) {
            Column(
                Modifier
                    .fillMaxHeight()
                    .width(drawerWidth)
                    .clip(RoundedCornerShape(topEnd = 28.dp, bottomEnd = 28.dp))
                    .background(MaterialTheme.colorScheme.background)
                    .border(1.dp, extra.ring, RoundedCornerShape(topEnd = 28.dp, bottomEnd = 28.dp))
                    .clickable(plainInteraction(), null) {}
                    .statusBarsPadding()
                    .navigationBarsPadding(),
            ) {
                // Drawer header
                Row(
                    Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Logo(22.dp)
                    Text(tr("All sessions"), style = MaterialTheme.typography.titleMedium, modifier = Modifier.weight(1f))
                    RoundIconBtn(
                        icon = Icons.Filled.Home,
                        contentDescription = tr("Back to home"),
                        onClick = {
                            onDismiss()
                            onGoHome()
                        },
                        size = 36.dp,
                        iconSize = 18.dp,
                    )
                    RoundIconBtn(
                        icon = Icons.Filled.Add,
                        contentDescription = tr("New session"),
                        onClick = {
                            onDismiss()
                            onNewSession(currentNodeId, null)
                        },
                        size = 36.dp,
                        iconSize = 18.dp,
                        tint = MaterialTheme.colorScheme.primary,
                    )
                }

                Box(Modifier.weight(1f).fillMaxWidth()) {
                    SessionsPane(
                        state = state,
                        standing = null,
                        drawer = true,
                        currentNodeId = currentNodeId,
                        currentSessionName = currentSessionName,
                        onOpenSession = { nid, name ->
                            onDismiss()
                            onOpenSession(nid, name)
                        },
                        onNewSession = { nid, ws ->
                            onDismiss()
                            onNewSession(nid, ws)
                        },
                    )
                }

                GroupDivider(0.dp)
                val openAppearance = LocalOpenAppearance.current
                Row(
                    Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    PillChip(
                        label = tr("Appearance"),
                        onClick = {
                            onDismiss()
                            openAppearance()
                        },
                        leading = { Dot(MaterialTheme.colorScheme.primary, 8.dp) },
                    )
                    PillChip(
                        label = tr("Usage"),
                        onClick = {
                            onDismiss()
                            onOpenUsage()
                        },
                    )
                    Spacer(Modifier.weight(1f))
                    PillChip(
                        label = tr("New session"),
                        onClick = {
                            onDismiss()
                            onNewSession(null, null)
                        },
                        textColor = MaterialTheme.colorScheme.onPrimary,
                        containerColor = MaterialTheme.colorScheme.primary,
                        borderColor = Color.Transparent,
                    )
                }
            }
        }
    }
}

/**
 * Shared sessions browser used by both [HomeScreen] and [SessionDrawer], supporting:
 * - Instant search across session titles, agent names, workspaces and machines
 * - Sliding `SegmentedPill` switching between `按状态` (Inbox) and `按机器` (Hierarchy)
 * - Real brand agent icons & animated walking Clawd crab for running Claude sessions
 */
@Composable
private fun SessionsPane(
    state: AppState,
    standing: Standing.SignedIn?,
    drawer: Boolean,
    currentNodeId: String?,
    currentSessionName: String?,
    onOpenSession: (nodeId: String, sessionName: String) -> Unit,
    onNewSession: (nodeId: String?, workspace: String?) -> Unit,
    onOpenKnowledge: ((nodeId: String, workspace: String, title: String) -> Unit)? = null,
    onOpenWorkspace: ((nodeId: String, workspace: String, title: String) -> Unit)? = null,
    onOpenServer: ((nodeId: String) -> Unit)? = null,
) {
    val extra = LocalExtra.current
    val seenRevs = LocalSeenRevs.current
    var query by rememberSaveable { mutableStateOf("") }
    var viewMode by rememberSaveable { mutableStateOf(HomeViewMode.STATUS) }
    val expanded = remember { mutableStateMapOf<String, Boolean>() }
    val collapsedWorkspaces = remember { mutableStateMapOf<String, Boolean>() }
    val tree = remember(state.nodes) { buildSessionTree(state.nodes) }

    val hasLiveRunning = remember(state.nodes) {
        state.nodes.values.any { data ->
            data.node.state == NodeState.NODE_STATE_ONLINE &&
                data.sessions.values.any { !it.hasArchiveTime() && !it.attention && it.state == SessionState.SESSION_STATE_RUNNING && it.hasTurnStartTime() }
        }
    }
    var nowMs by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(hasLiveRunning) {
        if (!hasLiveRunning) return@LaunchedEffect
        while (true) {
            nowMs = System.currentTimeMillis()
            delay(1_000L)
        }
    }

    val allFlat = remember(state.nodes, seenRevs) {
        buildList {
            for ((nid, data) in state.nodes) {
                val online = data.node.state == NodeState.NODE_STATE_ONLINE
                for (s in data.sessions.values) {
                    if (!s.hasArchiveTime()) {
                        add(
                            FlatSession(
                                nodeId = nid,
                                nodeTitle = data.node.title,
                                workspaceTitle = data.workspaces[s.workspace]?.title.orEmpty(),
                                online = online,
                                session = s,
                            ),
                        )
                    }
                }
            }
        }.sortedWith(
            compareByDescending<FlatSession> { it.online && it.session.attention }
                .thenByDescending { it.online && it.session.state == SessionState.SESSION_STATE_RUNNING }
                .thenByDescending { it.online && isUnseenCompletion(it.session, seenRevs[timelineKey(it.nodeId, it.session.name)]) }
                .thenByDescending { it.session.pinned }
                .thenByDescending { it.session.updateTime.seconds },
        )
    }

    val trimmedQuery = query.trim()
    val filteredFlat = remember(allFlat, trimmedQuery) {
        if (trimmedQuery.isEmpty()) allFlat
        else allFlat.filter { item ->
            item.session.title.contains(trimmedQuery, ignoreCase = true) ||
                agentProductName(item.session.agent).contains(trimmedQuery, ignoreCase = true) ||
                item.nodeTitle.contains(trimmedQuery, ignoreCase = true) ||
                item.workspaceTitle.contains(trimmedQuery, ignoreCase = true) ||
                item.session.worktreeBranch.contains(trimmedQuery, ignoreCase = true)
        }
    }

    Column(Modifier.fillMaxSize()) {
        // Search pill + SegmentedPill toggle
        Column(
            Modifier
                .fillMaxWidth()
                .padding(horizontal = if (drawer) 12.dp else 16.dp)
                .padding(bottom = 8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Row(
                Modifier
                    .fillMaxWidth()
                    .height(42.dp)
                    .raisedSurface(CircleShape, lift = 2.dp)
                    .padding(horizontal = 14.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Icon(Icons.Filled.Search, contentDescription = null, modifier = Modifier.size(17.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                BasicTextField(
                    value = query,
                    onValueChange = { query = it },
                    singleLine = true,
                    textStyle = MaterialTheme.typography.bodyMedium.copy(color = MaterialTheme.colorScheme.onSurface),
                    cursorBrush = SolidColor(MaterialTheme.colorScheme.primary),
                    modifier = Modifier.weight(1f),
                    decorationBox = { inner ->
                        Box(contentAlignment = Alignment.CenterStart) {
                            if (query.isEmpty()) {
                                Text(tr("Search sessions, projects or agents"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.72f))
                            }
                            inner()
                        }
                    },
                )
                if (query.isNotEmpty()) {
                    Icon(
                        Icons.Filled.Close,
                        contentDescription = tr("Clear search"),
                        modifier = Modifier.size(16.dp).clickable { query = "" },
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }

            if (trimmedQuery.isEmpty()) {
                SegmentedPill(
                    options = listOf(HomeViewMode.STATUS to tr("By status"), HomeViewMode.MACHINE to tr("By machine")),
                    selected = viewMode,
                    onSelect = { viewMode = it },
                    modifier = Modifier.fillMaxWidth(),
                    height = 36.dp,
                )
            }
        }

        LazyColumn(
            Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(
                start = if (drawer) 12.dp else 16.dp,
                end = if (drawer) 12.dp else 16.dp,
                top = 4.dp,
                bottom = if (drawer) 16.dp else 96.dp,
            ),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            if (!drawer && standing != null) {
                items(state.pairings, key = { "pair:${it.pairing}" }) { PairingCard(standing, it) }
                items(state.nodeEnrollments, key = { "enroll:${it.enrollment}" }) { NodeEnrollmentCard(standing, it) }
            }

            if (state.stream == Stream.CONNECTING && state.nodes.isEmpty()) {
                item(key = "connecting") {
                    Box(Modifier.fillMaxWidth().padding(48.dp), contentAlignment = Alignment.Center) {
                        Column(horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp)) {
                            Clawd("walk", unit = ClawdSize.Inline)
                            Muted(tr("Connecting to the machine mesh…"))
                        }
                    }
                }
                return@LazyColumn
            }

            if (trimmedQuery.isNotEmpty() || viewMode == HomeViewMode.STATUS) {
                val waiting = filteredFlat.filter { it.online && it.session.attention }
                val running = filteredFlat.filter { it.online && !it.session.attention && it.session.state == SessionState.SESSION_STATE_RUNNING }
                val recent = filteredFlat.filter { !it.online || (!it.session.attention && it.session.state != SessionState.SESSION_STATE_RUNNING) }

                if (filteredFlat.isEmpty()) {
                    item(key = "empty-inbox") {
                        EmptySessionsHero(
                            searching = trimmedQuery.isNotEmpty(),
                            onNew = { onNewSession(null, null) },
                        )
                    }
                } else {
                    if (waiting.isNotEmpty()) {
                        item(key = "hdr-waiting") { InboxSectionHeader(tr("Pending"), waiting.size, extra.warning) }
                        item(key = "grp-waiting") {
                            SurfaceGroup {
                                waiting.forEachIndexed { idx, item ->
                                    if (idx > 0) GroupDivider(60.dp)
                                    SessionCardRow(
                                        session = item.session,
                                        subtitle = formatSessionPlace(item.nodeTitle, item.workspaceTitle),
                                        online = item.online,
                                        unseen = false,
                                        promptKind = pendingPromptKind(state.timelines[timelineKey(item.nodeId, item.session.name)]?.items),
                                        nowMs = nowMs,
                                        selected = item.nodeId == currentNodeId && item.session.name == currentSessionName,
                                        onClick = { onOpenSession(item.nodeId, item.session.name) },
                                    )
                                }
                            }
                        }
                    }
                    if (running.isNotEmpty()) {
                        item(key = "hdr-running") { InboxSectionHeader(tr("Running"), running.size, MaterialTheme.colorScheme.primary) }
                        item(key = "grp-running") {
                            SurfaceGroup {
                                running.forEachIndexed { idx, item ->
                                    if (idx > 0) GroupDivider(60.dp)
                                    SessionCardRow(
                                        session = item.session,
                                        subtitle = formatSessionPlace(item.nodeTitle, item.workspaceTitle),
                                        online = item.online,
                                        unseen = false,
                                        promptKind = null,
                                        nowMs = nowMs,
                                        selected = item.nodeId == currentNodeId && item.session.name == currentSessionName,
                                        onClick = { onOpenSession(item.nodeId, item.session.name) },
                                    )
                                }
                            }
                        }
                    }
                    if (recent.isNotEmpty()) {
                        item(key = "hdr-recent") { InboxSectionHeader(if (trimmedQuery.isNotEmpty()) tr("Matches") else tr("Recent sessions"), recent.size, null) }
                        item(key = "grp-recent") {
                            SurfaceGroup {
                                recent.forEachIndexed { idx, item ->
                                    if (idx > 0) GroupDivider(60.dp)
                                    val unseen = item.online && isUnseenCompletion(item.session, seenRevs[timelineKey(item.nodeId, item.session.name)])
                                    SessionCardRow(
                                        session = item.session,
                                        subtitle = formatSessionPlace(item.nodeTitle, item.workspaceTitle),
                                        online = item.online,
                                        unseen = unseen,
                                        promptKind = null,
                                        nowMs = nowMs,
                                        selected = item.nodeId == currentNodeId && item.session.name == currentSessionName,
                                        onClick = { onOpenSession(item.nodeId, item.session.name) },
                                    )
                                }
                            }
                        }
                    }
                }
            } else {
                // Machine & workspace hierarchy view
                for (machine in state.machines()) {
                    val machineId = machine.nodeId
                    val data = machineId?.let { state.nodes[it] }
                    val workspaces = machine.workspaces
                    val count = workspaces.sumOf { (owner, ws) ->
                        state.nodes.getValue(owner).sessions.values.count { !it.hasArchiveTime() && it.workspace == ws.name }
                    }
                    item(key = machine.key) {
                        if (data != null && machineId != null) {
                            NodeHeaderCard(
                                data = data,
                                sessionCount = count,
                                onClick = onOpenServer?.let { fn -> { fn(machineId) } },
                            )
                        } else {
                            InboxSectionHeader(machine.key.removePrefix("ssh:"), count, null)
                        }
                    }
                    for ((id, ws) in workspaces) {
                        val runner = state.nodes.getValue(id)
                        val nodeOnline = runner.node.state == NodeState.NODE_STATE_ONLINE
                        val activeSessions = runner.sessions.values.filter { !it.hasArchiveTime() && it.workspace == ws.name }
                        val roots = activeSessions
                            .filter { "$id/${it.name}" !in tree.nested }
                            .sortedWith(compareByDescending<Session> { it.pinned }.thenByDescending { it.updateTime.seconds })
                            .groupBy { it.workspace }
                        val wsKey = "$id:${ws.name}"
                        val wsCollapsed = collapsedWorkspaces[wsKey] == true
                        val wsSessions = activeSessions.filter { it.workspace == ws.name }
                        val rows = flattenWorkspaceTree(id, roots[ws.name].orEmpty(), tree, expanded)
                        val aggregate = if (wsCollapsed && nodeOnline) {
                            aggregateSessionStatus(wsSessions) { s ->
                                isUnseenCompletion(s, seenRevs[timelineKey(id, s.name)])
                            }
                        } else {
                            null
                        }
                        val workingStart = if (aggregate == AggregateStatus.WORKING) {
                            wsSessions
                                .filter { !it.attention && it.state == SessionState.SESSION_STATE_RUNNING && it.hasTurnStartTime() }
                                .minByOrNull { it.turnStartTime.seconds }
                                ?.turnStartTime
                        } else {
                            null
                        }
                        item(key = "ws-card:$wsKey") {
                            SurfaceGroup(modifier = if (!nodeOnline) Modifier.alpha(0.52f) else Modifier) {
                                WorkspaceHeaderRow(
                                    title = ws.title,
                                    path = ws.path,
                                    sessionCount = wsSessions.size,
                                    collapsed = wsCollapsed,
                                    aggregate = aggregate,
                                    workingElapsed = workingStart?.let { elapsedTurnSeconds(it, nowMs)?.let(::formatLiveDuration) },
                                    onToggleCollapse = { collapsedWorkspaces[wsKey] = !wsCollapsed },
                                    onOpenKnowledge = onOpenKnowledge?.let { fn -> { fn(id, ws.name, ws.title) } },
                                    onOpenFiles = onOpenWorkspace?.let { fn -> { fn(id, ws.name, ws.title) } },
                                    onNew = { onNewSession(id, ws.name) },
                                )
                                if (!wsCollapsed && rows.isNotEmpty()) {
                                    GroupDivider(0.dp)
                                    rows.forEachIndexed { idx, row ->
                                        if (idx > 0) GroupDivider(60.dp)
                                        val rowNodeData = state.nodes[row.nodeId]
                                        val rowOnline = rowNodeData?.node?.state == NodeState.NODE_STATE_ONLINE
                                        val rowNodeTitle = rowNodeData?.node?.title ?: row.nodeId
                                        val rowWsTitle = rowNodeData?.workspaces?.get(row.session.workspace)?.title ?: ws.title
                                        val isOpen = isParentExpanded(row.key, row.childStats, expanded)
                                        val unseen = rowOnline && isUnseenCompletion(row.session, seenRevs[timelineKey(row.nodeId, row.session.name)])
                                        SessionCardRow(
                                            session = row.session,
                                            subtitle = formatSessionPlace(rowNodeTitle, rowWsTitle),
                                            online = rowOnline,
                                            unseen = unseen,
                                            promptKind = if (row.session.attention) pendingPromptKind(state.timelines[timelineKey(row.nodeId, row.session.name)]?.items) else null,
                                            nowMs = nowMs,
                                            selected = row.nodeId == currentNodeId && row.session.name == currentSessionName,
                                            depth = row.depth,
                                            hasChildren = row.childStats != null,
                                            expanded = isOpen,
                                            onToggleExpand = if (row.childStats != null) {
                                                { expanded[row.key] = !isOpen }
                                            } else {
                                                null
                                            },
                                            onClick = { onOpenSession(row.nodeId, row.session.name) },
                                        )
                                    }
                                }
                            }
                        }
                    }
                    if (data?.node?.state == NodeState.NODE_STATE_ONLINE && workspaces.isEmpty()) {
                        item(key = "empty:$machineId") {
                            Muted(tr("No workspaces yet; add a directory in the web panel."), Modifier.padding(horizontal = 8.dp, vertical = 2.dp))
                        }
                    }
                }
                if (!drawer && standing != null) {
                    item(key = "add-node-guide") {
                        AddNodeGuideCard(standing.hub.baseUrl)
                    }
                }
            }
        }
    }
}

private data class FlatSession(
    val nodeId: String,
    val nodeTitle: String,
    val workspaceTitle: String,
    val online: Boolean,
    val session: Session,
)

private data class SessionRef(val nodeId: String, val session: Session) {
    val key: String get() = "$nodeId/${session.name}"
}

private data class ChildStats(val total: Int, val running: Int, val waiting: Int)

private data class SessionTree(
    val childrenByParent: Map<String, List<SessionRef>>,
    val nested: Set<String>,
)

private data class TreeRow(
    val nodeId: String,
    val session: Session,
    val depth: Int,
    val childStats: ChildStats?,
) {
    val key: String get() = "$nodeId/${session.name}"
}

private fun buildSessionTree(nodes: Map<String, NodeData>): SessionTree {
    val all = HashMap<String, SessionRef>()
    for ((nid, data) in nodes) {
        for (s in data.sessions.values) {
            if (!s.hasArchiveTime()) all["$nid/${s.name}"] = SessionRef(nid, s)
        }
    }
    val children = HashMap<String, MutableList<SessionRef>>()
    val nested = HashSet<String>()
    for (ref in all.values) {
        val parent = if (ref.session.hasParent()) ref.session.parent else null
        if (parent == null || parent.session.isBlank()) continue
        val pKey = "${parent.nodeId.ifBlank { ref.nodeId }}/${parent.session}"
        if (pKey == ref.key || pKey !in all) continue
        if (ref.session.pinned) continue
        children.getOrPut(pKey) { mutableListOf() }.add(ref)
        nested.add(ref.key)
    }
    for (list in children.values) {
        list.sortByDescending { it.session.updateTime.seconds }
    }
    return SessionTree(children, nested)
}

private fun collectChildStats(parentKey: String, tree: SessionTree, visited: MutableSet<String> = HashSet()): ChildStats? {
    val kids = tree.childrenByParent[parentKey].orEmpty()
    if (kids.isEmpty()) return null
    var total = 0
    var running = 0
    var waiting = 0
    for (k in kids) {
        if (!visited.add(k.key)) continue
        total++
        if (k.session.attention) waiting++
        else if (k.session.state == SessionState.SESSION_STATE_RUNNING) running++
        collectChildStats(k.key, tree, visited)?.let { sub ->
            total += sub.total
            running += sub.running
            waiting += sub.waiting
        }
    }
    return ChildStats(total, running, waiting)
}

private fun isParentExpanded(key: String, stats: ChildStats?, expanded: Map<String, Boolean>): Boolean =
    expanded[key] ?: (stats != null && (stats.waiting > 0 || stats.running > 0))

private fun flattenWorkspaceTree(
    nodeId: String,
    roots: List<Session>,
    tree: SessionTree,
    expanded: Map<String, Boolean>,
): List<TreeRow> {
    val out = ArrayList<TreeRow>()
    fun walk(nid: String, s: Session, depth: Int) {
        val key = "$nid/${s.name}"
        val stats = if (depth < 3) collectChildStats(key, tree) else null
        out.add(TreeRow(nid, s, depth, stats))
        if (stats != null && isParentExpanded(key, stats, expanded) && depth < 3) {
            for (kid in tree.childrenByParent[key].orEmpty()) {
                walk(kid.nodeId, kid.session, depth + 1)
            }
        }
    }
    for (r in roots) walk(nodeId, r, 0)
    return out
}

internal fun compactModelLabel(raw: String): String {
    val s = raw.trim()
    if (s.isBlank() || s == "default") return ""
    return s
        .removePrefix("claude-")
        .removePrefix("anthropic/")
        .removePrefix("openai/")
        .removePrefix("google/")
        .replace(Regex("-20\\d{6}$"), "")
}

private fun formatSessionPlace(nodeTitle: String, workspaceTitle: String): String =
    listOf(nodeTitle, workspaceTitle).filter { it.isNotBlank() }.joinToString(" / ")

private fun pendingPromptKind(items: List<Item>?): PromptKind? =
    items?.lastOrNull { it.bodyCase == Item.BodyCase.PROMPT && it.prompt.state == PromptState.PROMPT_STATE_PENDING }?.prompt?.kind

@Composable
private fun InboxSectionHeader(title: String, count: Int, dotColor: Color?) {
    Row(
        Modifier.padding(start = 6.dp, top = 4.dp, bottom = 0.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        if (dotColor != null) Dot(dotColor, 7.dp)
        Text(
            text = "$title · $count",
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun EmptySessionsHero(searching: Boolean, onNew: () -> Unit) {
    Column(
        Modifier
            .fillMaxWidth()
            .padding(vertical = 44.dp, horizontal = 24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Clawd(
            pose = if (searching) "front" else "stretch",
            unit = ClawdSize.Hero,
            rest = if (searching) 7000 else 0,
        )
        Text(
            if (searching) tr("No matching sessions") else tr("Which agent should get to work today?"),
            style = MaterialTheme.typography.titleMedium,
            color = MaterialTheme.colorScheme.onSurface,
        )
        Muted(
            if (searching) tr("Try another keyword, or switch to \"By machine\" to browse all workspaces.")
            else tr("Runs Claude Code, Antigravity, Codex, Gemini and other agents across machines from one place."),
        )
        if (!searching) {
            Button(onClick = onNew, shape = CircleShape) {
                Icon(Icons.Filled.Add, contentDescription = null, modifier = Modifier.size(18.dp))
                Spacer(Modifier.width(6.dp))
                Text(tr("New session"))
            }
        }
    }
}

@Composable
private fun StreamDot(stream: Stream) {
    val extra = LocalExtra.current
    val (color, label) = when (stream) {
        Stream.LIVE -> extra.success to tr("Connected")
        Stream.CONNECTING -> MaterialTheme.colorScheme.onSurfaceVariant to tr("Establishing connection")
        Stream.RECONNECTING -> extra.warning to tr("Reconnecting")
    }
    Box(Modifier.semantics { contentDescription = label }) { Dot(color, 7.dp) }
}

@Composable
private fun NodeHeaderCard(data: NodeData, sessionCount: Int, onClick: (() -> Unit)? = null) {
    val node = data.node
    val extra = LocalExtra.current
    val offline = node.state == NodeState.NODE_STATE_OFFLINE
    Column(
        Modifier
            .fillMaxWidth()
            .then(if (offline) Modifier.alpha(0.55f) else Modifier)
            .then(
                if (onClick != null) {
                    Modifier.clip(RoundedCornerShape(10.dp)).clickable(onClick = onClick)
                } else {
                    Modifier
                },
            )
            .padding(start = 6.dp, end = 6.dp, top = 6.dp, bottom = 0.dp),
        verticalArrangement = Arrangement.spacedBy(3.dp),
    ) {
        Row(
            Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            when (node.state) {
                NodeState.NODE_STATE_ONLINE -> Dot(if (node.pendingBuild.isBlank()) extra.success else extra.warning, 7.dp)
                NodeState.NODE_STATE_CONNECTING -> CircularProgressIndicator(Modifier.size(11.dp), strokeWidth = 1.5.dp)
                else -> Dot(MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.4f), 7.dp)
            }
            Text(
                when (node.state) {
                    NodeState.NODE_STATE_OFFLINE -> tr("{0} · offline", node.title)
                    NodeState.NODE_STATE_ONLINE -> "${node.title} · $sessionCount"
                    else -> node.title
                },
                style = MaterialTheme.typography.labelLarge,
                fontWeight = FontWeight.SemiBold,
                color = if (offline) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.onSurface,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f, fill = false),
            )
            when (node.state) {
                NodeState.NODE_STATE_CONNECTING -> Muted("${node.phase}…")
                NodeState.NODE_STATE_OFFLINE -> {
                    if (node.error.isNotBlank()) {
                        Text(node.error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.labelSmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
                else -> {}
            }
        }
        val update = pendingUpdate(node)
        if (update != null) {
            Text(
                update,
                style = MaterialTheme.typography.labelSmall,
                color = extra.warning,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun WorkspaceHeaderRow(
    title: String,
    path: String,
    sessionCount: Int,
    collapsed: Boolean,
    aggregate: AggregateStatus?,
    workingElapsed: String?,
    onToggleCollapse: () -> Unit,
    onOpenKnowledge: (() -> Unit)? = null,
    onOpenFiles: (() -> Unit)? = null,
    onNew: () -> Unit,
) {
    val extra = LocalExtra.current
    // The arrow folds the workspace; its name and path open its files, as before folding existed.
    Row(
        Modifier
            .fillMaxWidth()
            .padding(start = 4.dp, end = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Box(
            Modifier
                .size(36.dp)
                .clip(CircleShape)
                .clickable(onClick = onToggleCollapse),
            contentAlignment = Alignment.Center,
        ) {
            Icon(
                if (collapsed) Icons.AutoMirrored.Filled.KeyboardArrowRight else Icons.Filled.KeyboardArrowDown,
                contentDescription = if (collapsed) tr("Expand workspace") else tr("Collapse workspace"),
                modifier = Modifier.size(16.dp),
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        Column(
            Modifier
                .weight(1f)
                .clickable(onClick = onOpenFiles ?: onToggleCollapse)
                .padding(vertical = 11.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(title, style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(
                if (collapsed) tr("{0} sessions", sessionCount) else path,
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (collapsed) {
            when (aggregate) {
                AggregateStatus.ATTENTION -> StatusBadge(tr("Pending"), extra.warning)
                AggregateStatus.WORKING -> LiveDurationBadge(workingElapsed ?: tr("Running"))
                AggregateStatus.UNSEEN -> StatusBadge(tr("Done"), extra.success)
                null -> {}
            }
        } else {
            if (onOpenKnowledge != null) {
                PillChip(
                    label = tr("Knowledge"),
                    onClick = onOpenKnowledge,
                    leading = {
                        Icon(
                            Icons.Outlined.Description,
                            contentDescription = null,
                            modifier = Modifier.size(14.dp),
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    },
                    containerColor = extra.raised,
                    borderColor = extra.ring,
                )
            }
            RoundIconBtn(
                icon = Icons.Filled.Add,
                contentDescription = tr("New session in {0}", title),
                onClick = onNew,
                size = 34.dp,
                iconSize = 18.dp,
                flat = true,
                tint = MaterialTheme.colorScheme.primary,
            )
        }
    }
}

@Composable
private fun StatusBadge(
    label: String,
    tint: Color,
    container: Color = tint.copy(alpha = 0.14f),
) {
    Text(
        text = label,
        style = MaterialTheme.typography.labelSmall,
        fontWeight = FontWeight.SemiBold,
        color = tint,
        maxLines = 1,
        modifier = Modifier
            .clip(CircleShape)
            .background(container)
            .padding(horizontal = 8.dp, vertical = 3.dp),
    )
}

@Composable
private fun LiveDurationBadge(label: String) {
    val primary = MaterialTheme.colorScheme.primary
    Row(
        Modifier
            .clip(CircleShape)
            .background(primary.copy(alpha = 0.14f))
            .padding(horizontal = 8.dp, vertical = 3.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        Dot(primary, 6.dp)
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            fontWeight = FontWeight.SemiBold,
            color = primary,
            maxLines = 1,
        )
    }
}

@Composable
private fun SessionCardRow(
    session: Session,
    subtitle: String,
    online: Boolean,
    unseen: Boolean,
    promptKind: PromptKind?,
    nowMs: Long,
    selected: Boolean,
    depth: Int = 0,
    hasChildren: Boolean = false,
    expanded: Boolean = false,
    onToggleExpand: (() -> Unit)? = null,
    onClick: () -> Unit,
) {
    val extra = LocalExtra.current
    val running = online && session.state == SessionState.SESSION_STATE_RUNNING
    val attention = online && session.attention
    val failed = online && session.state == SessionState.SESSION_STATE_FAILED
    val bold = attention || running || unseen
    val startPad = (14 + depth * 16).dp
    val rowBg = if (selected) MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.55f) else Color.Transparent

    Row(
        Modifier
            .fillMaxWidth()
            .then(if (!online) Modifier.alpha(0.50f) else Modifier)
            .background(rowBg)
            .clickable(onClick = onClick)
            .padding(start = startPad, end = 14.dp, top = 13.dp, bottom = 13.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        if (hasChildren && onToggleExpand != null) {
            Box(Modifier.size(22.dp).clickable(onClick = onToggleExpand), contentAlignment = Alignment.Center) {
                Icon(
                    if (expanded) Icons.Filled.KeyboardArrowDown else Icons.AutoMirrored.Filled.KeyboardArrowRight,
                    contentDescription = if (expanded) tr("Collapse child sessions") else tr("Expand child sessions"),
                    modifier = Modifier.size(18.dp),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        } else if (depth > 0) {
            Text("└", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.outline)
        }

        // Brand emblem container: animated Clawd only when online and active.
        Box(
            Modifier
                .size(36.dp)
                .clip(RoundedCornerShape(11.dp))
                .background(
                    when {
                        attention -> extra.warning.copy(alpha = 0.14f)
                        isClaudeAgent(session.agent) && running -> extra.clay.copy(alpha = 0.14f)
                        else -> extra.chip
                    },
                ),
            contentAlignment = Alignment.Center,
        ) {
            if (isClaudeAgent(session.agent) && (running || attention)) {
                Clawd(
                    pose = "walk",
                    unit = ClawdSize.Mark,
                )
            } else {
                AgentBrandIcon(agent = session.agent, size = 20.dp)
            }
        }

        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                if (online && session.titleGenerating) {
                    CircularProgressIndicator(
                        modifier = Modifier.size(11.dp),
                        strokeWidth = 1.5.dp,
                        color = MaterialTheme.colorScheme.primary,
                    )
                }
                Text(
                    text = session.title.ifBlank { tr("Untitled session") },
                    modifier = Modifier.weight(1f, fill = false),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    style = MaterialTheme.typography.bodyMedium,
                    fontWeight = if (bold) FontWeight.Bold else FontWeight.Normal,
                    color = when {
                        bold -> MaterialTheme.colorScheme.onSurface
                        else -> MaterialTheme.colorScheme.onSurfaceVariant
                    }.copy(alpha = if (online && session.titleGenerating) 0.72f else 1f),
                )
            }
            if (subtitle.isNotBlank()) {
                Text(
                    text = subtitle,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }

        when {
            !online -> StatusBadge(tr("Offline"), MaterialTheme.colorScheme.onSurfaceVariant, extra.chip)
            attention -> when (promptKind) {
                PromptKind.PROMPT_KIND_QUESTION -> StatusBadge(tr("Awaiting answer"), MaterialTheme.colorScheme.primary)
                PromptKind.PROMPT_KIND_PLAN -> StatusBadge(tr("Plan awaiting confirmation"), MaterialTheme.colorScheme.primary)
                PromptKind.PROMPT_KIND_TOOL_APPROVAL -> StatusBadge(tr("Awaiting approval"), extra.warning)
                else -> StatusBadge(tr("Pending"), extra.warning)
            }
            running -> {
                val elapsed = if (session.hasTurnStartTime()) elapsedTurnSeconds(session.turnStartTime, nowMs) else null
                LiveDurationBadge(elapsed?.let(::formatLiveDuration) ?: tr("Working"))
            }
            failed -> StatusBadge(tr("Failed"), MaterialTheme.colorScheme.error)
            unseen -> StatusBadge(tr("Done"), extra.success)
            else -> Text(
                text = ago(session.updateTime),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

/** A device asking to be let in, for the owner to approve after comparing codes. */
@Composable
private fun PairingCard(standing: Standing.SignedIn, p: Pairing) {
    val attempt = rememberAttempt()
    fun decide(approve: Boolean) = attempt(if (approve) tr("Couldn't approve") else tr("Couldn't deny")) {
        standing.hub.devices.decidePairing(decidePairingRequest {
            pairing = p.pairing
            this.approve = approve
        }).getOrThrow()
    }
    SurfaceGroup(color = MaterialTheme.colorScheme.primaryContainer) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    tr("Device"),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onPrimaryContainer,
                    modifier = Modifier
                        .clip(CircleShape)
                        .background(MaterialTheme.colorScheme.onPrimaryContainer.copy(alpha = 0.12f))
                        .padding(horizontal = 8.dp, vertical = 2.dp),
                )
                Text(tr("\"{0}\" wants to sign in", p.title), style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onPrimaryContainer)
            }
            Muted(tr("From {0}. Check that the code on its screen matches", p.remoteAddr))
            Text(p.code, fontFamily = FontFamily.Monospace, fontWeight = FontWeight.Bold, fontSize = 22.sp, letterSpacing = 4.sp)
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                OutlinedButton(onClick = { decide(false) }, shape = CircleShape) { Text(tr("Deny")) }
                Spacer(Modifier.width(8.dp))
                Button(onClick = { decide(true) }, enabled = p.proven, shape = CircleShape) { Text(if (p.proven) tr("Approve") else tr("Waiting for the other side to verify…")) }
            }
        }
    }
}

/** A reverse node asking to enroll with the hub, shown distinctly from user device pairings. */
@Composable
private fun NodeEnrollmentCard(standing: Standing.SignedIn, e: NodeEnrollment) {
    val attempt = rememberAttempt()
    var code by rememberSaveable(e.enrollment) { mutableStateOf("") }
    val canApprove = e.proven && code.length == 6
    val entry = e.role == EnrollmentRole.ENROLLMENT_ROLE_ENTRY
    val what = if (entry) tr("Entry") else tr("Node")
    fun decide(approve: Boolean) = attempt(if (approve) tr("Couldn't approve {0}", what) else tr("Couldn't deny {0}", what)) {
        standing.hub.nodes.decideNodeEnrollment(decideNodeEnrollmentRequest {
            enrollment = e.enrollment
            this.approve = approve
            if (approve) this.code = code
        }).getOrThrow()
    }
    val meta = if (e.hasMetadata()) e.metadata else null
    val hostLine = buildList {
        val identity = listOfNotNull(
            meta?.user?.takeIf { it.isNotBlank() },
            meta?.hostname?.takeIf { it.isNotBlank() },
        ).joinToString("@")
        if (identity.isNotBlank()) add(identity)
        val platform = listOfNotNull(
            meta?.os?.takeIf { it.isNotBlank() },
            meta?.arch?.takeIf { it.isNotBlank() },
        ).joinToString("/")
        if (platform.isNotBlank()) add(platform)
    }.joinToString(" · ")

    SurfaceGroup(color = MaterialTheme.colorScheme.secondaryContainer) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    if (entry) tr("Entry") else tr("Node"),
                    style = MaterialTheme.typography.labelSmall,
                    fontWeight = FontWeight.SemiBold,
                    color = MaterialTheme.colorScheme.onPrimary,
                    modifier = Modifier
                        .clip(CircleShape)
                        .background(MaterialTheme.colorScheme.primary)
                        .padding(horizontal = 8.dp, vertical = 2.dp),
                )
                Text(
                    if (entry) tr("\"{0}\" wants to join as an entry", e.title) else tr("\"{0}\" wants to register as a node", e.title),
                    style = MaterialTheme.typography.titleSmall,
                    color = MaterialTheme.colorScheme.onSecondaryContainer,
                )
            }
            if (hostLine.isNotBlank()) {
                Text(hostLine, fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSecondaryContainer)
            }
            val sourceLine = buildList {
                add(tr("From {0}", e.remoteAddr.ifBlank { tr("unknown address") }))
                if (e.keyFingerprint.isNotBlank()) add(e.keyFingerprint)
            }.joinToString(" · ")
            Muted(sourceLine)
            OutlinedTextField(
                value = code,
                onValueChange = { raw -> code = raw.filter(Char::isDigit).take(6) },
                enabled = e.proven,
                singleLine = true,
                label = { Text(if (entry) tr("Enter the new entry's 6-digit code") else tr("Enter the 6-digit code from the node's terminal")) },
                textStyle = MaterialTheme.typography.titleMedium.copy(
                    fontFamily = FontFamily.Monospace,
                    letterSpacing = 4.sp,
                ),
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                modifier = Modifier.fillMaxWidth(),
            )
            Muted(if (entry) tr("Once approved, this entry can also sign the roster (approve or remove devices, nodes and entries). Make sure it's your own machine.") else tr("Once approved, this node can orchestrate other nodes through cross-node delegation."))
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                OutlinedButton(onClick = { decide(false) }, shape = CircleShape) { Text(tr("Deny")) }
                Spacer(Modifier.width(8.dp))
                Button(onClick = { decide(true) }, enabled = canApprove, shape = CircleShape) {
                    Text(if (e.proven) tr("Allow") else if (entry) tr("Waiting for the other side to verify…") else tr("Waiting for the node to verify…"))
                }
            }
        }
    }
}

/** Manual enrollment instructions for adding another machine via `tether-node join`. */
@Composable
private fun AddNodeGuideCard(hubUrl: String) {
    val clipboard = LocalClipboardManager.current
    val snackbar = LocalSnackbar.current
    val scope = rememberCoroutineScope()
    val extra = LocalExtra.current
    val cmd = "tether-node join ${hubUrl.trimEnd('/')}"
    SurfaceGroup {
        Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween, modifier = Modifier.fillMaxWidth()) {
                Text(tr("Add machine (node connects in)"), style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.SemiBold)
                OutlinedButton(
                    onClick = {
                        clipboard.setText(AnnotatedString(cmd))
                        scope.launch { snackbar.showSnackbar(tr("Registration command copied")) }
                    },
                    shape = CircleShape,
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 4.dp),
                ) {
                    Text(tr("Copy command"), style = MaterialTheme.typography.labelMedium)
                }
            }
            Muted(tr("Run this on the machine, then enter the 6-digit code its terminal shows in the approval card above:"))
            Text(
                cmd,
                fontFamily = FontFamily.Monospace,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurface,
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(10.dp))
                    .background(extra.chip)
                    .padding(horizontal = 10.dp, vertical = 8.dp),
            )
            Muted(tr("After approval, run tether-node serve to stay online. Plain HTTP on a LAN needs --allow-insecure-http."))
        }
    }
}

@Composable
fun Muted(text: String, modifier: Modifier = Modifier) {
    Text(text, modifier, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
fun SectionDivider() = HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant)
