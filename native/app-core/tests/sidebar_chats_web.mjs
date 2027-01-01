// Optional differential for sidebar_chats_projection.rs. Load the Web client's real modules
// with its own Vite configuration, without a listening server or a copy of its ordering rules.
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const inputs = JSON.parse(readFileSync(0, 'utf8'));
const web = new URL('../../../web/', import.meta.url);
const { createServer } = createRequire(new URL('package.json', web))('vite');
const server = await createServer({
  root: fileURLToPath(web), logLevel: 'error', server: { middlewareMode: true, hmr: false, watch: null },
});
try {
  const { personaChatOrder } = await server.ssrLoadModule('/src/views/sidebar-persona-order.ts');
  const { sidebarConversations } = await server.ssrLoadModule('/src/lib/direction-conversations.ts');
  const { normalizeTree } = await server.ssrLoadModule('/src/lib/direction-tree.ts');
  const { buildTaskChatFallback } = await server.ssrLoadModule('/src/lib/conversation-origins.ts');
  const ids = rows => rows.map(row => row.session_id);
  const results = inputs.map(input => {
    const filed = Object.entries(input.filed ?? {});
    const order = personaChatOrder({
      assistant: input.assistant,
      conversations: sidebarConversations(input.conversations, []),
      preview: { tags: new Map() }, mutes: { spaces: [], sessions: [] },
      recentCount: input.recent_limit === 0 ? Number.MAX_SAFE_INTEGER : (input.recent_limit ?? 5),
      treeRunningIds: new Set(input.running), treeNeedsYouIds: new Set(input.needs_you),
      // The native snapshot carries the resolved session IDs, not a task list or run history.
      taskChats: input.task_chats && buildTaskChatFallback(
        input.task_chats.map((run_session_id, i) => ({ id: `task-${i}`, run_session_id })), [], input.assistant.main,
      ),
      directionTree: normalizeTree({ directions: filed.map(([id, chats]) => ({
        id, name: id, sessions: chats.map(session_id => ({
          machine_id: input.assistant.machine_id, session_id, title: session_id,
          assistant: true, source: 'owner', state: 'working',
        })),
      })) }),
      filedShown: filed.length > 0,
    });
    return {
      directions: order.orthogonal ? [] : order.directions.map(d => d.id),
      pinned: ids(order.displayedPins),
      groups: order.tagGroups.map(g => ({ tag: g.tag, color: g.color, chats: ids(g.items) })),
      waiting: ids(order.plan.waiting), recent: ids(order.plan.recent),
    };
  });
  process.stdout.write(JSON.stringify(results));
} finally {
  await server.close();
}
