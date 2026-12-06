/// <reference types="vite/client" />

interface ImportMetaEnv {
  readonly VITE_ADMIN_BASE_URL?: string
  readonly VITE_DATA_BASE_URL?: string
  readonly VITE_USE_FIXTURE?: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}
