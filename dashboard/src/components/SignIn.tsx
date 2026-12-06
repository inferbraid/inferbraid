import { useState, type FormEvent } from 'react'
import { ArrowRight, KeyRound, Layers3, LoaderCircle, Route, ShieldCheck } from 'lucide-react'

export function SignIn({ onSignIn }: { onSignIn: (token: string) => Promise<void> }) {
  const [token, setToken] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || !token.trim()) return
    setBusy(true)
    setError(null)
    try {
      await onSignIn(token.trim())
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Sign-in failed. Try again.')
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="grid min-h-dvh bg-white lg:grid-cols-[minmax(0,1.08fr)_minmax(0,1fr)]">
      <aside className="login-aside relative isolate flex flex-col overflow-hidden bg-chrome px-6 py-6 text-white sm:px-10 lg:p-12 xl:p-16">
        <div className="flex items-center gap-3">
          <img src="/inferbraid.svg" alt="" width={40} height={40} className="size-10 shrink-0" />
          <div>
            <p className="text-lg font-semibold leading-tight tracking-tight">InferBraid</p>
            <p className="text-xs text-slate-400">Gateway administration</p>
          </div>
        </div>
        <div className="hidden max-w-xl flex-1 flex-col justify-center py-16 lg:flex">
          <p className="eyebrow mb-5 text-indigo-300">Control plane workspace</p>
          <h2 className="text-5xl font-semibold leading-[1.08] tracking-[-0.045em] text-white xl:text-6xl">
            Inference gateway<br />control plane.
          </h2>
          <p className="mt-6 max-w-sm text-base leading-7 text-slate-300">
            Inspect gateway configuration, preview versioned changes, and see when releases converge.
          </p>
          <div className="mt-10 flex flex-wrap gap-2 text-sm text-slate-300">
            <span className="login-tag"><Layers3 size={15} aria-hidden="true" /> Configuration</span>
            <span className="login-tag"><Route size={15} aria-hidden="true" /> Routing diagnostics</span>
          </div>
        </div>
        <p className="hidden border-t border-white/10 pt-5 text-xs text-slate-400 lg:block">
          InferBraid / Admin console
        </p>
      </aside>
      <div className="flex items-center justify-center px-6 py-16 sm:px-10">
        <div className="w-full max-w-sm">
          <span className="icon-tile mb-6"><KeyRound size={20} aria-hidden="true" /></span>
          <p className="eyebrow text-accent mb-2">Admin access</p>
          <h1 className="text-3xl font-semibold tracking-tight text-slate-950 sm:text-4xl">Sign in to InferBraid</h1>
          <p className="muted mt-3">Use a bearer token issued by your InferBraid administrator.</p>
          <form className="mt-7 space-y-4" onSubmit={submit} aria-busy={busy} data-testid="sign-in-form">
            <label>
              Admin bearer token
              <input
                type="password"
                name="token"
                autoComplete="off"
                spellCheck={false}
                placeholder="Enter your token"
                required
                disabled={busy}
                value={token}
                onChange={(e) => setToken(e.target.value)}
                data-testid="token-input"
              />
            </label>
            {error ? <p className="error" role="alert" data-testid="auth-error">{error}</p> : null}
            <button type="submit" className="btn btn-primary w-full" disabled={busy || !token.trim()}>
              {busy ? <><LoaderCircle size={16} className="motion-safe:animate-spin" aria-hidden="true" /> Signing in…</> : <>Sign in <ArrowRight size={16} aria-hidden="true" /></>}
            </button>
          </form>
          <p className="muted mt-6 flex items-start gap-2 border-t border-slate-200 pt-5 text-sm">
            <ShieldCheck size={17} className="mt-0.5 shrink-0 text-accent" aria-hidden="true" />
            Your token is exchanged for an HttpOnly session cookie (never stored in localStorage) and cleared when you sign out.
          </p>
        </div>
      </div>
    </main>
  )
}
