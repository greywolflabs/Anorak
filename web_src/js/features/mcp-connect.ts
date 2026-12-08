import {POST} from '../modules/fetch.ts';
import {confirmModal} from './comp/ConfirmModal.ts';
import {showErrorToast} from '../modules/toast.ts';
import {addDelegatedEventListener} from '../utils/dom.ts';

// A personal MCP sign-in (services/anorak/mcp_oauth.go StartMCPConnect): the server answers the provider's page to go
// to, or asks first when it would replace a connection made through another app.
export type MCPConnectAnswer = {redirect?: string, replace?: string, replaceToken?: string, error?: string};

export const mcpConnectURL = () => `${window.config.appSubUrl}/user/settings/agents/mcp/connect`;

export async function postMCPConnect(data: Record<string, string>): Promise<MCPConnectAnswer> {
  const resp = await POST(mcpConnectURL(), {data: new URLSearchParams(data)});
  let body: Record<string, string> = {};
  try {
    body = await resp.json();
  } catch {} // an answer that isn't JSON: its status says why
  if (resp.status === 409) return {replace: body.replace, replaceToken: body.replace_token};
  if (!resp.ok) return {error: body.errorMessage || resp.statusText};
  return {redirect: body.redirect};
}

// startMCPConnect asks before replacing, then sends the browser to the provider, which brings it back to return_to.
// It answers the error to show, '' when it's on its way or the person declined.
export async function startMCPConnect(data: Record<string, string>, replaceHeader: string): Promise<string> {
  let answer = await postMCPConnect(data);
  if (answer.replace !== undefined) {
    if (!await confirmModal({header: replaceHeader, content: answer.replace})) return '';
    answer = await postMCPConnect({...data, replace: answer.replaceToken!});
  }
  if (answer.error !== undefined) return answer.error;
  if (answer.redirect) window.location.assign(answer.redirect);
  return '';
}

// initMCPConnectButtons wires the server-rendered Connect buttons (Home, a node's Runs as card): data-mcp-connect holds
// the form as JSON, data-replace-header the replace question's title.
export function initMCPConnectButtons() {
  addDelegatedEventListener(document, 'click', '[data-mcp-connect]', async (btn: HTMLButtonElement) => {
    if (btn.classList.contains('is-loading')) return;
    btn.classList.add('is-loading');
    try {
      const data = JSON.parse(btn.getAttribute('data-mcp-connect')!);
      const err = await startMCPConnect({...data, return_to: window.location.pathname + window.location.search}, btn.getAttribute('data-replace-header')!);
      if (err) showErrorToast(err);
    } catch (err) {
      showErrorToast(String(err));
    } finally {
      btn.classList.remove('is-loading');
    }
  });
  // Home's × on a node that needed a connection: data-mcp-dismiss is where to post, the row goes with it
  addDelegatedEventListener(document, 'click', '[data-mcp-dismiss]', async (btn: HTMLButtonElement) => {
    const resp = await POST(btn.getAttribute('data-mcp-dismiss')!);
    if (!resp.ok) {
      showErrorToast(resp.statusText);
      return;
    }
    const group = btn.closest('[data-mcp-need]')!;
    btn.closest('[data-mcp-need-node]')!.remove();
    if (!group.querySelector('[data-mcp-need-node]')) group.remove();
  });
}
