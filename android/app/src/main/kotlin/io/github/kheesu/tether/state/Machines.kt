package io.github.kheesu.tether.state

import tether.node.v1.Workspace

data class UnifiedWorkspace(val runnerNodeId: String, val workspace: Workspace)

data class Machine(val key: String, val nodeId: String?, val workspaces: MutableList<UnifiedWorkspace> = mutableListOf())

/** Display groups preserve the runner id for session, file and terminal calls. */
fun AppState.machines(): List<Machine> {
    val groups = linkedMapOf<String, Machine>()
    val aliases = mutableMapOf<String, String>()
    for ((id, data) in nodes.entries.sortedByDescending { it.value.node.entryHost }) {
        groups["node:$id"] = Machine("node:$id", id)
        if (data.node.sshHost.isNotEmpty() && data.node.wslDistro.isEmpty()) {
            aliases["ssh:" + data.node.sshHost] = "node:$id"
        }
    }
    for ((id, data) in nodes) {
        for (ws in data.workspaces.values.sortedBy { it.createTime.seconds }) {
            val target = ws.target.takeUnless { it.isEmpty() || it == "local" } ?: "node:$id"
            val key = aliases[target] ?: target
            groups.getOrPut(key) { Machine(key, null) }.workspaces.add(UnifiedWorkspace(id, ws))
        }
    }
    return groups.values.toList()
}
