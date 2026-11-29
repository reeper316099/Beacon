// Types the UI shares with the Go engine (go/internal/core/types.go). Same JSON shapes.

export type ActionKind =
  'open' | 'reveal' | 'copy' | 'paste' | 'run' | 'url' | 'deeplink' | 'custom'

export interface Action {
  id: string
  title: string
  kind: ActionKind
  payload: unknown
  confirm?: boolean
  shortcut?: string
}

export interface Preview {
  type: 'markdown' | 'image' | 'text'
  value: string
}

export interface ResultItem {
  id: string
  providerId: string
  title: string
  subtitle?: string
  icon?: string
  kind: string
  score: number
  keywords?: string[]
  preview?: Preview
  primary: Action
  actions?: Action[]
  frecencyKey?: string
  sensitive?: boolean
}
