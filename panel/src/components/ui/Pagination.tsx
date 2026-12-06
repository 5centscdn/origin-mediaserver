'use client'

import React, { useEffect, useMemo, useState } from 'react'
import clsx from 'clsx'
import { ChevronLeft, ChevronRight } from 'lucide-react'

/** Page sizes offered in the "Show … per page" select; 0 means all rows. */
export const PAGE_SIZES = [10, 25, 50, 100, 0] as const

function readSize(key: string | undefined, fallback: number): number {
  if (!key) return fallback
  try {
    const v = Number(window.localStorage.getItem(`pagesize:${key}`))
    return (PAGE_SIZES as readonly number[]).includes(v) ? v : fallback
  } catch {
    return fallback
  }
}

/**
 * Client-side paging for a list that is already fully loaded. The chosen
 * page size is remembered per `storageKey` in localStorage (a per-viewer
 * convenience; the list works the same without it). The page is clamped
 * when the list shrinks, e.g. after a delete on the last page.
 */
export function usePagination<T>(items: T[] | undefined, storageKey?: string, defaultSize = 25) {
  const [pageSize, setPageSizeState] = useState(defaultSize)
  const [page, setPage] = useState(1)

  useEffect(() => {
    setPageSizeState(readSize(storageKey, defaultSize))
  }, [storageKey, defaultSize])

  const total = items?.length ?? 0
  const pageCount = pageSize === 0 ? 1 : Math.max(1, Math.ceil(total / pageSize))
  const current = Math.min(page, pageCount)

  const pageItems = useMemo(() => {
    if (!items) return []
    if (pageSize === 0) return items
    return items.slice((current - 1) * pageSize, current * pageSize)
  }, [items, pageSize, current])

  const setPageSize = (n: number) => {
    setPageSizeState(n)
    setPage(1)
    if (storageKey) {
      try {
        window.localStorage.setItem(`pagesize:${storageKey}`, String(n))
      } catch {
        /* storage unavailable: keep it for this visit only */
      }
    }
  }

  return { pageItems, page: current, setPage, pageSize, setPageSize, pageCount, total }
}

/** Page numbers to show: first, last, and a window around the current page. */
function pageList(current: number, count: number): (number | '…')[] {
  if (count <= 7) return Array.from({ length: count }, (_, i) => i + 1)
  const out: (number | '…')[] = [1]
  const lo = Math.max(2, current - 1)
  const hi = Math.min(count - 1, current + 1)
  if (lo > 2) out.push('…')
  for (let i = lo; i <= hi; i++) out.push(i)
  if (hi < count - 1) out.push('…')
  out.push(count)
  return out
}

/**
 * Table footer: "Total N entries. Show [size] per page" and page buttons.
 * Pair with usePagination.
 */
export function Pagination({
  total,
  page,
  pageCount,
  pageSize,
  onPage,
  onPageSize,
  noun = 'entries',
  className,
}: {
  total: number
  page: number
  pageCount: number
  pageSize: number
  onPage: (p: number) => void
  onPageSize: (n: number) => void
  noun?: string
  className?: string
}) {
  const btn =
    'inline-flex h-8 min-w-8 items-center justify-center rounded-md px-2 text-[13px] font-medium transition-colors ' +
    'focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary-fg ' +
    'disabled:opacity-40 disabled:pointer-events-none'
  return (
    <div
      className={clsx(
        'flex flex-wrap items-center justify-end gap-x-4 gap-y-2 border-t border-border px-4 py-3 text-sm text-fg-secondary',
        className,
      )}
    >
      <div className="flex items-center gap-2">
        <span>
          Total <span className="font-semibold text-fg">{total}</span> {noun}. Show
        </span>
        <select
          aria-label="Rows per page"
          value={pageSize}
          onChange={(e) => onPageSize(Number(e.target.value))}
          className="h-8 rounded-md border border-border bg-surface px-2 text-[13px] text-fg focus:border-primary focus:outline-none"
        >
          {PAGE_SIZES.map((n) => (
            <option key={n} value={n}>
              {n === 0 ? 'All' : n}
            </option>
          ))}
        </select>
        <span>per page</span>
      </div>
      {pageCount > 1 && (
        <nav aria-label="Pagination" className="flex items-center gap-1">
          <button
            type="button"
            className={clsx(btn, 'text-fg-secondary hover:bg-elevated hover:text-fg')}
            onClick={() => onPage(page - 1)}
            disabled={page <= 1}
            aria-label="Previous page"
          >
            <ChevronLeft size={16} />
          </button>
          {pageList(page, pageCount).map((p, i) =>
            p === '…' ? (
              <span key={`gap${i}`} className="px-1 text-fg-muted">
                …
              </span>
            ) : (
              <button
                key={p}
                type="button"
                className={clsx(
                  btn,
                  p === page ? 'bg-primary text-white' : 'text-fg-secondary hover:bg-elevated hover:text-fg',
                )}
                onClick={() => onPage(p)}
                aria-current={p === page ? 'page' : undefined}
              >
                {p}
              </button>
            ),
          )}
          <button
            type="button"
            className={clsx(btn, 'text-fg-secondary hover:bg-elevated hover:text-fg')}
            onClick={() => onPage(page + 1)}
            disabled={page >= pageCount}
            aria-label="Next page"
          >
            <ChevronRight size={16} />
          </button>
        </nav>
      )}
    </div>
  )
}
