package io.github.kheesu.tether.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.CloudOff
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import kotlinx.coroutines.delay
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.unit.dp
import io.github.kheesu.tether.tr
import tether.node.v1.Workspace

// How a workspace on another machine shows, as on the web: its host next to
// its name, and one banner while the node can't reach the host.

/** The ssh host a workspace's files are on, "" for one on its node. */
fun Workspace.remoteHost(): String = if (target.startsWith("ssh:")) target.removePrefix("ssh:") else ""

/** Where the workspace is: host:path on another machine, else its path. */
fun Workspace.location(): String = remoteHost().let { if (it.isEmpty()) path else "$it:$path" }

/** Whether the node's last check found the workspace's machine unreachable. */
fun Workspace.hostUnreachable(): Boolean = hasTargetStatus() && !targetStatus.reachable

/** A banner while the node can't reach a remote workspace's host; nothing otherwise. */
@Composable
fun RemoteHostBanner(workspace: Workspace?, modifier: Modifier = Modifier) {
    if (workspace == null) return
    val down = workspace.hostUnreachable()
    var lost by remember(workspace.target) { mutableStateOf(false) }
    LaunchedEffect(down, workspace.target) {
        if (down && workspace.target.startsWith("node:")) {
            lost = true
        } else if (lost) {
            delay(4000)
            lost = false
        }
    }
    if (!down) {
        if (lost && workspace.hasTargetStatus()) {
            Text(
                tr("Reconnected. Check command results before retrying."),
                modifier = modifier.padding(horizontal = 14.dp, vertical = 4.dp),
                style = MaterialTheme.typography.labelSmall,
            )
        }
        return
    }
    val host = workspace.remoteHost().ifEmpty { workspace.target.removePrefix("node:") }
    val error = MaterialTheme.colorScheme.error
    Row(
        modifier
            .fillMaxWidth()
            .padding(horizontal = 14.dp, vertical = 4.dp)
            .clip(RoundedCornerShape(12.dp))
            .background(error.copy(alpha = 0.12f))
            .border(1.dp, error.copy(alpha = 0.35f), RoundedCornerShape(12.dp))
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Icon(Icons.Outlined.CloudOff, contentDescription = null, tint = error, modifier = Modifier.size(16.dp))
        Text(
            if (workspace.target.startsWith("node:")) tr("Reconnecting to {0}. Remote commands may still be running. Check their status before retrying.", host) else tr("{0} can't be reached: {1}. The session is kept; its tools fail until {0} is back.", host, workspace.targetStatus.error),
            style = MaterialTheme.typography.labelSmall,
            color = error,
        )
    }
}
