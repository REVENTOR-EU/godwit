import { useEffect, useState } from "react";
import type { CalDAVAccountInfo } from "./types";

interface AuthPromptModalProps {
  account: CalDAVAccountInfo | null;
  onClose: () => void;
  onSubmit: (accountId: number, overrideUrl: string, username: string, appPassword: string) => Promise<void>;
}

export function AuthPromptModal({ account, onClose, onSubmit }: AuthPromptModalProps) {
  const [url, setUrl] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!account) return;
    setUrl(account.url || "");
    setUsername(account.username || "");
    setPassword("");
    setError("");
  }, [account]);

  if (!account) return null;

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!account) return;
    setSaving(true);
    setError("");
    try {
      await onSubmit(account.id, url.trim(), username.trim(), password);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4 backdrop-blur-[1px]">
      <div className="w-full max-w-md rounded-xl border border-border bg-card text-card-foreground shadow-xl">
        <div className="flex items-center justify-between border-b border-border px-5 py-3.5">
          <h2 className="text-sm font-semibold">DAV App Password Required</h2>
          <button
            type="button"
            onClick={onClose}
            className="rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-muted"
          >
            ✕
          </button>
        </div>
        <form onSubmit={handleSubmit} className="space-y-3.5 p-5 text-xs">
          <p className="text-muted-foreground">
            Your server discovered a CalDAV/CardDAV endpoint for <strong>{account.name}</strong>, but
            returned <code className="rounded bg-muted px-1">401 Unauthorized</code> with your IMAP
            credentials (common when 2FA or dedicated DAV App Passwords are enabled).
          </p>
          {error && (
            <div className="rounded-md border border-destructive/40 bg-destructive/10 px-3 py-2 text-destructive">
              {error}
            </div>
          )}
          <div>
            <label className="mb-1 block text-muted-foreground">DAV Server URL</label>
            <input
              type="url"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder="https://mail.example.com/SOGo/dav/"
              className="w-full rounded-md border border-input bg-background px-2.5 py-1.5"
            />
          </div>
          <div>
            <label className="mb-1 block text-muted-foreground">Username</label>
            <input
              type="text"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              className="w-full rounded-md border border-input bg-background px-2.5 py-1.5"
            />
          </div>
          <div>
            <label className="mb-1 block text-muted-foreground">DAV App Password</label>
            <input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder="Enter dedicated DAV app password"
              className="w-full rounded-md border border-input bg-background px-2.5 py-1.5"
              autoFocus
            />
          </div>
          <div className="flex justify-end gap-2 border-t border-border pt-3">
            <button
              type="button"
              onClick={onClose}
              className="rounded-md border border-border px-3 py-1.5 hover:bg-muted"
            >
              Later
            </button>
            <button
              type="submit"
              disabled={saving || !password}
              className="rounded-md bg-primary px-3.5 py-1.5 font-medium text-primary-foreground hover:opacity-90 disabled:opacity-50"
            >
              {saving ? "Connecting..." : "Save & Sync"}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
