// A late 401 from a previous login must not clear the current session.
export function isCurrentSessionAuthorization(sent: unknown, currentToken: string | null): boolean {
  return !!currentToken && sent === `Bearer ${currentToken}`
}
