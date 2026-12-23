import { useState } from 'react'

import {
  fetchAttractions,
  fetchCopy,
  saveAttractions,
  savePageCopy,
  savePagePhotos,
  type Attraction,
  type PageCopy,
} from '../../lib/console'
import { useFollowMove } from '../../lib/focus'
import { ErrorNote, Loading } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import { Photos } from './Photos'
import { policySections, tokenNames } from '../../lib/policies'
import {
  Aside,
  Button,
  Card,
  Field,
  Input,
  SaveOutcome,
  Screen,
  Textarea,
  useSaving,
} from './ui'

/**
 * The words and the photographs on the public pages.
 *
 * On exactly the terms the email copy is held: a row is an override, and no row
 * means the page renders its structure with nothing in that slot. Nothing here
 * ships with words in it, because the words are the owner's — and a placeholder
 * paragraph about the inn is one that would still be on the public internet a
 * year later.
 *
 * Plain text, not markdown: blank lines separate paragraphs and that is the
 * whole of the formatting. A rich editor would mean either a parser in this
 * bundle or a way to put a <script> on the public site from a phone.
 *
 * The photographs use the same editor a room's do, so the alt-text rule has one
 * implementation and not two. They save on the same button but in a second
 * request, because on the server the prose and the gallery are separate rows
 * and emptying one must not take the other with it.
 */
export function PageCopyEditor() {
  const pages = useConsoleAsync(fetchCopy, [])

  // Which page is open, by slug. One at a time: this screen carries every page
  // on the site, and rendering all of their boxes at once made it a wall to
  // scroll through on a phone to reach the one being edited.
  const [open, setOpen] = useState<string | null>(null)

  return (
    <Screen title="Pages" subtitle="What the site says and shows about the inn.">
      {pages.loading && !pages.data && <Loading what="the pages" />}
      {pages.error && <ErrorNote error={pages.error} />}

      <Aside>
        Pick a page to edit it. If you empty the words, that part of the page is left out rather
        than shown to visitors as an empty box. The same goes for the photographs.
      </Aside>

      {pages.data?.map((page) => (
        <Page
          key={page.slug}
          page={page}
          open={open === page.slug}
          onToggle={() => setOpen(open === page.slug ? null : page.slug)}
          onSaved={pages.reload}
        />
      ))}

      <Nearby />
    </Screen>
  )
}

const placeUp = 'Move this place up'
const placeDown = 'Move this place down'

/**
 * The local-area page's nearby list.
 *
 * It sits on this screen rather than getting one of its own because it is part
 * of a page the owner edits here — but it is its own table and its own save,
 * because each entry has three fields and one of them is a link. Flattening
 * that into the prose box is what made the list unlinkable in the first place.
 */
function Nearby() {
  const { refresh } = useConsole()
  const loaded = useConsoleAsync(fetchAttractions, [])
  const [draft, setDraft] = useState<Attraction[] | null>(null)
  const saving = useSaving(refresh)

  const { root, moved } = useFollowMove()

  // Null until the list has arrived. The save replaces the whole list with
  // what is here, so with nothing loaded there is nothing to edit and no
  // button: an empty list saved in its place empties the public page.
  const list = draft ?? loaded.data

  function update(next: Attraction[]) {
    setDraft(next)
    saving.clear()
  }

  function set(places: Attraction[], index: number, next: Attraction) {
    update(places.map((a, i) => (i === index ? next : a)))
  }

  function move(places: Attraction[], from: number, by: number) {
    const to = from + by
    if (to < 0 || to >= places.length) return
    const next = [...places]
    ;[next[from], next[to]] = [next[to], next[from]]
    moved(by < 0 ? placeUp : placeDown, to)
    update(next)
  }

  return (
    <Card>
      <div className="flex flex-col gap-1">
        <span className="font-medium">Nearby highlights</span>
        <span className="text-sm text-neutral-500">
          The list on the local area page. The website and the few words about it can be left
          empty: the place then shows as just its name and how far it is.
        </span>
      </div>

      {loaded.loading && !loaded.data && <Loading what="the list" />}
      {loaded.error && <ErrorNote error={loaded.error} />}
      {/* contents: the box is only there to find the buttons in. */}
      <div ref={root} className="contents">
        {list?.map((place, i) => (
          // Two rows now rather than one: the name, the distance and the link
          // still sit on one line, and the sentence about the place gets the full
          // width under them. It is the only field here long enough to need it.
          // Every box is labelled, and the order and remove buttons sit under
          // the entry: on a phone they used to land between the link and the
          // description, as if they belonged to one of them.
          <div key={i} className="flex flex-col gap-2 rounded-lg border border-neutral-200 p-3">
            <div className="grid gap-2 sm:grid-cols-[1fr_12rem_1fr]">
              <Field label="Name">
                <Input
                  value={place.name}
                  placeholder="Franconia Notch State Park"
                  onChange={(e) => set(list, i, { ...place, name: e.target.value })}
                />
              </Field>
              <Field label="How far">
                <Input
                  value={place.distance}
                  placeholder="15 minutes away"
                  onChange={(e) => set(list, i, { ...place, distance: e.target.value })}
                />
              </Field>
              <Field label="Website (optional)">
                <Input
                  value={place.url}
                  placeholder="https://…"
                  onChange={(e) => set(list, i, { ...place, url: e.target.value })}
                />
              </Field>
            </div>

            <Field label="About it (optional)">
              <Textarea
                rows={2}
                value={place.description}
                placeholder="What this place is, in a sentence or two."
                onChange={(e) => set(list, i, { ...place, description: e.target.value })}
              />
            </Field>

            <div className="flex flex-wrap gap-2">
              <Button label={placeUp} onClick={() => move(list, i, -1)}>
                ↑
              </Button>
              <Button label={placeDown} onClick={() => move(list, i, 1)}>
                ↓
              </Button>
              <Button onClick={() => update(list.filter((_, j) => j !== i))}>
                Remove this place
              </Button>
            </div>
          </div>
        ))}
      </div>

      {list && (
        <div className="flex flex-wrap gap-2">
          <Button
            onClick={() =>
              update([...list, { name: '', distance: '', description: '', url: '' }])
            }
          >
            Add a place
          </Button>
          <Button
            kind="primary"
            onClick={() => saving.run(() => saveAttractions(list))}
            disabled={saving.working}
          >
            {saving.working ? 'Saving…' : 'Save the list'}
          </Button>
        </div>
      )}

      <SaveOutcome saving={saving} saved="Saved. The local area page shows it now." />
    </Card>
  )
}

const titles: Record<string, string> = {
  // The home page is one screenful of search over a photograph and renders no
  // prose at all, so the only thing here worth an owner's attention is which
  // photograph. Its stored words still feed the description a search engine
  // shows under the inn's name; that is not edited from here.
  home: 'Home (the backdrop photo)',
  rooms: 'The rooms page',
  restaurant: 'The restaurant',
  events: 'Events',
  about: 'About us',
  'local-area': 'The local area',
  policies: 'Policies (the introduction)',
  'policies-booking': 'Policies: booking a room',
  'policies-paying': 'Policies: paying',
  'policies-cancelling': 'Policies: changing your mind',
  'policies-privacy': 'Policies: your details',
}

// The home page takes photographs and nothing else. Kept as a list rather than
// a flag on the row, because it is a fact about how this site is built — the
// page has no prose slot to fill — and not something an owner should be able to
// switch on from a screen and then wonder why nothing appears.
const photosOnly = new Set(['home'])

function Page({
  page,
  open,
  onToggle,
  onSaved,
}: {
  page: PageCopy
  open: boolean
  onToggle: () => void
  onSaved: () => void
}) {
  const { refresh } = useConsole()
  // A policies section with nothing written opens with the wording the page shows.
  const shipped = policySections.find((s) => s.slug === page.slug)
  const [draft, setDraft] = useState(
    shipped && !page.written ? { ...page, heading: shipped.title, body: shipped.body } : page,
  )
  const saving = useSaving(refresh)

  const photos = photosOnly.has(page.slug)

  return (
    <Card>
      {/*
        The whole header is the control. A row that expands needs the tap target
        to be the row, not a chevron at the end of it — on a phone the latter is
        a miss waiting to happen.
      */}
      <button
        type="button"
        onClick={onToggle}
        className="flex w-full items-baseline justify-between gap-2 text-left"
      >
        <span className="min-w-0 font-medium">{titles[page.slug] ?? page.slug}</span>
        <span className="flex shrink-0 items-center gap-2">
          {!photos && !page.written && (
            <span className="rounded-full bg-neutral-100 px-2 py-0.5 text-xs whitespace-nowrap text-neutral-600">
              Nothing written yet
            </span>
          )}
          <span aria-hidden className="text-neutral-400">
            {open ? '▾' : '▸'}
          </span>
        </span>
      </button>

      {open && (
        <>
          {/*
            No heading box. The console edits the words a page already has; a
            second field that every page but one left blank was one more thing
            to scroll past and nothing to gain by filling in.
          */}
          {shipped && (
            <Field label="Section title">
              <Input
                value={draft.heading}
                onChange={(e) => {
                  setDraft({ ...draft, heading: e.target.value })
                  saving.clear()
                }}
              />
            </Field>
          )}

          {shipped && (
            <Aside>
              Each rule is a paragraph: its first line is the rule's name, the lines under it are the
              rule. Words in braces are filled in from Settings and the rates, so leave them as
              they are rather than typing the number: {tokenNames.map((t) => `{${t}}`).join(' ')}.
              Emptying the section brings back the original wording.
            </Aside>
          )}

          {!photos && (
            <Field label="Words" hint="Leave a blank line between paragraphs.">
              <Textarea
                rows={8}
                value={draft.body}
                onChange={(e) => {
                  setDraft({ ...draft, body: e.target.value })
                  saving.clear()
                }}
              />
            </Field>
          )}

          <Photos
            photos={draft.photos}
            onChange={(photos) => {
              setDraft({ ...draft, photos })
              saving.clear()
            }}
          />

          <Button
            kind="primary"
            onClick={() =>
              saving.run(async () => {
                // Two requests, one button. The photographs go second so a page
                // being emptied of prose — which deletes its row — still ends
                // with the gallery the owner left in place.
                //
                // A photographs-only page skips the first entirely rather than
                // sending back what it never showed: posting an untouched draft
                // is how a screen that cannot edit the words ends up rewriting
                // them anyway.
                if (!photos) await savePageCopy(draft)
                await savePagePhotos(draft.slug, draft.photos)
                onSaved()
              })
            }
            disabled={saving.working}
          >
            {saving.working ? 'Saving…' : 'Save'}
          </Button>

          <SaveOutcome saving={saving} saved="Saved. The page shows it now." />
        </>
      )}
    </Card>
  )
}
