// The settings pages and every row on them, for the settings navigation, its
// search and the command palette.

import {
  AppWindowIcon,
  ArchiveIcon,
  BookOpenTextIcon,
  BotIcon,
  CodeXmlIcon,
  FileDiffIcon,
  FolderTreeIcon,
  InfoIcon,
  KeyboardIcon,
  MessageSquareTextIcon,
  MessagesSquareIcon,
  PaletteIcon,
  PlugIcon,
  ServerIcon,
  Settings2Icon,
  ShieldCheckIcon,
  SquareTerminalIcon,
  type LucideIcon,
} from "lucide-react";
import { tr } from "~/lib/i18n";

export type SettingsSectionId =
  | "general"
  | "appearance"
  | "chat"
  | "terminal"
  | "diffs"
  | "keybindings"
  | "agents"
  | "fleet"
  | "plugins"
  | "new-session"
  | "workspaces"
  | "ide"
  | "editor"
  | "machines"
  | "devices"
  | "archived"
  | "about";

export interface SettingsSectionInfo {
  id: SettingsSectionId;
  title: string;
  icon: LucideIcon;
}

/** The navigation's groups in order; the first and the last show no name. */
export const SECTION_GROUPS: { title?: string; sections: SettingsSectionInfo[] }[] = [
  {
    sections: [
      { id: "general", title: tr("General"), icon: Settings2Icon },
      { id: "appearance", title: tr("Appearance"), icon: PaletteIcon },
      { id: "chat", title: tr("Chat"), icon: MessageSquareTextIcon },
      { id: "terminal", title: tr("Terminal"), icon: SquareTerminalIcon },
      { id: "diffs", title: tr("Diff"), icon: FileDiffIcon },
      { id: "keybindings", title: tr("Keyboard shortcuts"), icon: KeyboardIcon },
    ],
  },
  {
    title: tr("Agent"),
    sections: [
      { id: "agents", title: tr("Agent"), icon: BotIcon },
      { id: "fleet", title: tr("Skills & instructions"), icon: BookOpenTextIcon },
      { id: "plugins", title: tr("Plugins"), icon: PlugIcon },
      { id: "new-session", title: tr("New session"), icon: MessagesSquareIcon },
    ],
  },
  {
    title: tr("code"),
    sections: [
      { id: "ide", title: "IDE", icon: AppWindowIcon },
      { id: "workspaces", title: tr("Workspaces"), icon: FolderTreeIcon },
      { id: "editor", title: tr("Editor"), icon: CodeXmlIcon },
    ],
  },
  {
    title: tr("Connect"),
    sections: [
      { id: "machines", title: tr("Machine"), icon: ServerIcon },
      { id: "devices", title: tr("Devices and sign-in"), icon: ShieldCheckIcon },
    ],
  },
  {
    sections: [
      { id: "archived", title: tr("Archive"), icon: ArchiveIcon },
      { id: "about", title: tr("About"), icon: InfoIcon },
    ],
  },
];

export const SECTIONS: SettingsSectionInfo[] = SECTION_GROUPS.flatMap((g) => g.sections);

export function sectionOf(id: string): SettingsSectionInfo | undefined {
  return SECTIONS.find((s) => s.id === id);
}

export interface SettingsEntry {
  /** The row's DOM id; a page's own id, which the page carries, for pages without fixed rows. */
  id: string;
  title: string;
  section: SettingsSectionId;
  keywords: string[];
}

export const SETTINGS_INDEX: SettingsEntry[] = [
  { id: "notifications", title: tr("Session notifications"), section: "general", keywords: [tr("Notifications"), tr("System notification"), tr("Sound"), tr("sound")] },
  { id: "in-app-notifications", title: tr("In-app notifications"), section: "general", keywords: [tr("Notifications"), tr("alert"), "toast"] },
  { id: "session-sort", title: tr("Session order"), section: "general", keywords: [tr("Sidebar"), tr("sort"), tr("Recent activity"), tr("Created")] },
  { id: "running-shelf", title: tr("In-progress group"), section: "general", keywords: [tr("Sidebar"), tr("in progress"), tr("Run")] },
  { id: "hide-child-sessions", title: tr("Hide child sessions"), section: "general", keywords: [tr("Sidebar"), tr("Child session"), tr("delegation")] },
  { id: "confirm-archive", title: tr("Confirm before archiving"), section: "general", keywords: [tr("Confirmations"), tr("Archive")] },
  { id: "confirm-delete", title: tr("Confirm before deleting"), section: "general", keywords: [tr("Confirmations"), tr("Delete"), tr("Remove")] },
  { id: "confirm-terminal-close", title: tr("Confirm before closing terminals"), section: "general", keywords: [tr("Confirmations"), tr("Terminal"), tr("Close")] },
  { id: "language", title: tr("Language"), section: "general", keywords: ["language", "English", "中文", tr("Display")] }, // i18n-ignore
  { id: "time-format", title: tr("Time format"), section: "general", keywords: [tr("time"), tr("12-hour"), tr("24-hour"), tr("clock")] },
  { id: "color-scheme", title: tr("Color scheme"), section: "appearance", keywords: [tr("Theme"), tr("Light"), tr("Dark"), tr("dark"), tr("light"), tr("System")] },
  { id: "theme", title: tr("Theme preset"), section: "appearance", keywords: [tr("Color theme"), tr("starlight"), tr("polar night"), tr("Black"), tr("warm"), tr("neutral"), tr("deep sea"), tr("forest"), tr("iris"), "claude", "codex", "t3code"] },
  { id: "system-accent-color", title: tr("Accent color"), section: "appearance", keywords: [tr("system color"), tr("accent"), tr("custom color"), tr("theme color"), "accent", "t3code"] },
  { id: "system-background-color", title: tr("Background"), section: "appearance", keywords: [tr("background color"), tr("Black"), tr("black background"), tr("white text"), "background", "oled", tr("custom background")] },
  { id: "chat-width", title: tr("Chat width"), section: "appearance", keywords: [tr("width"), tr("Comfortable"), tr("Full width")] },
  { id: "ui-font-size", title: tr("Interface font size"), section: "appearance", keywords: [tr("Font size"), tr("font size"), tr("zoom")] },
  { id: "code-font-size", title: tr("Code font size"), section: "appearance", keywords: [tr("Font size"), tr("code"), tr("font size")] },
  { id: "code-font-family", title: tr("Code font"), section: "appearance", keywords: [tr("Font"), tr("monospace"), tr("code")] },
  { id: "code-wrap", title: tr("Wrap code"), section: "appearance", keywords: [tr("wrap"), tr("code")] },
  { id: "send-shortcut", title: tr("Send with"), section: "chat", keywords: [tr("Send"), tr("enter"), "Enter", tr("wrap")] },
  { id: "show-reasoning", title: tr("Show thinking"), section: "chat", keywords: [tr("Reasoning"), tr("reasoning"), "reasoning"] },
  { id: "expand-work-groups", title: tr("Expand work steps by default"), section: "chat", keywords: [tr("Expand"), tr("work steps"), tr("tool calls")] },
  { id: "auto-title", title: tr("Automatic session titles"), section: "chat", keywords: [tr("auto rename"), tr("auto title"), tr("title"), tr("naming"), "t3code"] },
  { id: "auto-title-instructions", title: tr("title instructions"), section: "chat", keywords: [tr("auto title"), tr("title prompt"), tr("Rename"), "instructions", "t3code"] },
  { id: "terminal-font-size", title: tr("Font size"), section: "terminal", keywords: [tr("Terminal"), tr("Font size"), tr("font size")] },
  { id: "terminal-font-family", title: tr("Font"), section: "terminal", keywords: [tr("Terminal"), tr("Font")] },
  { id: "terminal-cursor-style", title: tr("Cursor style"), section: "terminal", keywords: [tr("Terminal"), tr("cursor"), tr("Block"), tr("Bar"), tr("Underline")] },
  { id: "terminal-cursor-blink", title: tr("Blinking cursor"), section: "terminal", keywords: [tr("Terminal"), tr("cursor"), tr("blink")] },
  { id: "terminal-scrollback", title: tr("Scrollback"), section: "terminal", keywords: [tr("Terminal"), tr("Roll back"), tr("history"), "scrollback"] },
  { id: "diff-layout", title: tr("Layout"), section: "diffs", keywords: [tr("Diff"), tr("Unified"), tr("Side by side"), "diff"] },
  { id: "diff-word-diff", title: tr("Word diff"), section: "diffs", keywords: [tr("Diff"), tr("word-level"), tr("highlight"), "word"] },
  { id: "diff-ignore-whitespace", title: tr("Ignore whitespace changes"), section: "diffs", keywords: [tr("Diff"), tr("whitespace"), tr("spaces")] },
  { id: "diff-collapsed", title: tr("Collapse files by default"), section: "diffs", keywords: [tr("Diff"), tr("fold")] },
  { id: "keybindings", title: tr("Keyboard shortcuts"), section: "keybindings", keywords: [tr("Keyboard shortcuts"), tr("keyboard"), tr("keys")] },
  { id: "agents", title: tr("Agent"), section: "agents", keywords: [tr("enable"), tr("disable"), tr("Executable"), tr("Path"), tr("Probe again"), "claude", "codex"] },
  { id: "fleet", title: tr("Skills & instructions"), section: "fleet", keywords: [tr("Global instructions"), tr("Hub-managed skills"), "CLAUDE.md", "AGENTS.md", "GEMINI.md", "SKILL.md", "fleet"] },
  { id: "plugins", title: tr("Plugins"), section: "plugins", keywords: [tr("Plugins"), tr("Account quota"), tr("Accounts"), "quota", "rate limit", "mcp", "skill", "openrouter", "llm", "api key", "endpoint"] },
  { id: "new-session", title: tr("Default agent and model"), section: "new-session", keywords: [tr("New session"), tr("Model"), tr("Mode"), tr("Plan")] },
  { id: "workspaces", title: tr("Workspaces"), section: "workspaces", keywords: [tr("Workspaces"), tr("Projects"), tr("Scripts"), tr("Rename"), tr("Delete")] },
  { id: "ide-activity-bar-location", title: tr("Activity bar position"), section: "ide", keywords: ["ide", tr("Activity bar"), tr("Sidebar"), tr("Left side"), tr("top"), tr("Hidden"), "settings.json"] },
  { id: "ide-side-bar-location", title: tr("Primary sidebar position"), section: "ide", keywords: ["ide", tr("Primary sidebar"), tr("Left side"), tr("Right side"), tr("Layout"), "settings.json"] },
  { id: "ide-status-bar-visible", title: tr("Show status bar"), section: "ide", keywords: ["ide", tr("status bar"), tr("bottom"), "settings.json"] },
  { id: "ide-menu-bar-visibility", title: tr("Menu bar display"), section: "ide", keywords: ["ide", tr("Menu bar"), tr("Compact"), tr("Hidden"), "settings.json"] },
  { id: "ide-aux-default-visible", title: tr("Show chat by default"), section: "ide", keywords: ["ide", tr("chat bar"), tr("Agent"), tr("Sidebar"), "settings.json"] },
  { id: "ide-panel-default-visible", title: tr("Show terminal panel by default"), section: "ide", keywords: ["ide", tr("Terminal panel"), tr("bottom panel"), "settings.json"] },
  { id: "editor-tab-size", title: tr("Tab size"), section: "ide", keywords: [tr("Built-in editor"), tr("indentation"), "tab", tr("spaces")] },
  { id: "editor-insert-spaces", title: tr("Indent using spaces"), section: "ide", keywords: [tr("Built-in editor"), tr("indentation"), "tab", tr("spaces"), tr("tabs")] },
  { id: "editor-minimap", title: tr("Minimap"), section: "ide", keywords: [tr("Built-in editor"), tr("Minimap"), "minimap", tr("minimap")] },
  { id: "editor-sticky-scroll", title: tr("Sticky scroll"), section: "ide", keywords: [tr("Built-in editor"), tr("Sticky scroll"), "sticky", tr("outline")] },
  { id: "editor", title: tr("Preferred editor"), section: "editor", keywords: [tr("Editor"), "VS Code", "Cursor", "Windsurf", "Zed", tr("Open")] },
  { id: "editor-hosts", title: tr("SSH host"), section: "editor", keywords: [tr("Editor"), "ssh", tr("host"), "Remote-SSH"] },
  { id: "machines", title: tr("Machine"), section: "machines", keywords: [tr("Machine"), tr("Node"), tr("Add machine"), tr("Remove"), "ssh"] },
  { id: "remote-file-write-policy", title: tr("Writes to another machine"), section: "machines", keywords: [tr("Cross-machine file transfer"), tr("Ask for approval"), tr("Allow automatically"), tr("Workspaces"), "file", "push", "pull", "copy", "transfer"] },
  { id: "entries", title: tr("Entry"), section: "devices", keywords: [tr("Entry"), tr("multiple entries"), tr("failover"), tr("backup"), "entry"] },
  { id: "devices", title: tr("Devices and sign-in"), section: "devices", keywords: [tr("Device"), tr("Sign in"), "passkey", tr("pairing"), tr("Sign out")] },
  { id: "archived", title: tr("Archived sessions"), section: "archived", keywords: [tr("Archive"), tr("Unarchive")] },
  { id: "about", title: tr("About"), section: "about", keywords: [tr("Version"), tr("build"), tr("About"), "t3code"] },
];

/** The entries whose title, page or keywords hold query, ignoring case. */
export function searchSettings(query: string): SettingsEntry[] {
  const needle = query.trim().toLowerCase();
  return SETTINGS_INDEX.filter((e) =>
    [e.title, sectionOf(e.section)!.title, ...e.keywords].some((s) => s.toLowerCase().includes(needle)),
  );
}
