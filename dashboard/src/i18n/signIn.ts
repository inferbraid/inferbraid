import type { Locale } from './index'

const en = {
  signInFailedTryAgain: "Sign-in failed. Try again.",
  gatewayAdministration: "Gateway administration",
  controlPlaneWorkspace: "Control plane workspace",
  inferenceGateway: "Inference gateway",
  controlPlane: "control plane.",
  inspectGatewayConfigurationPreviewVersionedChanges: "Inspect gateway configuration, preview versioned changes, and see when releases converge.",
  configuration: "Configuration",
  routingDiagnostics: "Routing diagnostics",
  inferbraidAdminConsole: "InferBraid / Admin console",
  adminAccess: "Admin access",
  signInToInferbraid: "Sign in to InferBraid",
  useABearerTokenIssuedBy: "Use a bearer token issued by your InferBraid administrator.",
  adminBearerToken: "Admin bearer token",
  enterYourToken: "Enter your token",
  signingIn: "Signing in…",
  signIn: "Sign in",
  yourTokenIsExchangedForAn: "Your token is exchanged for an HttpOnly session cookie (never stored in localStorage) and cleared when you sign out.",
}

const zh = {
  signInFailedTryAgain: "登录失败，请检查令牌后重试。",
  gatewayAdministration: "网关管理",
  controlPlaneWorkspace: "控制面工作区",
  inferenceGateway: "推理网关",
  controlPlane: "控制面",
  inspectGatewayConfigurationPreviewVersionedChanges: "查看网关配置，预览版本变更并跟踪发布收敛进度。",
  configuration: "配置管理",
  routingDiagnostics: "路由诊断",
  inferbraidAdminConsole: "InferBraid 管理控制台",
  adminAccess: "管理员访问",
  signInToInferbraid: "登录 InferBraid",
  useABearerTokenIssuedBy: "请使用 InferBraid 管理员签发的 Bearer 令牌。",
  adminBearerToken: "管理员 Bearer 令牌",
  enterYourToken: "输入令牌",
  signingIn: "正在登录…",
  signIn: "登录",
  yourTokenIsExchangedForAn: "令牌用于换取 HttpOnly 会话 Cookie，不写入 localStorage。退出时会清除会话。",
}

export const signInCopy = { en, 'zh-CN': zh } satisfies Record<Locale, typeof en>
