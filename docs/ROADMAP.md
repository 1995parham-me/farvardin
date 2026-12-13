# Roadmap

What is planned, roughly in order. Each item says why it matters.

## Next

- **A lockout for DAV basic auth.** The web UI's login locks an address out after five failures; the DAV endpoint checks bcrypt with no such limit, so a password can be guessed there as fast as bcrypt allows.
- **Addresses, photos and groups in the web UI's contact form.** MCP edits them today; the form keeps them on the card untouched.
- **Apple's crop rectangle in the photo guard.** A thumbnail a phone made from only the cropped part (`X-ABCROP-RECTANGLE`) of the stored photo can look like a new photo and replace it.

## Later

- **Scheduling** (RFC 6638) for invitations between principals on the same server, and iMIP for the rest.
- **Several principals** with their own stores and shared collections.
- **The `expand` element of `calendar-data`.** `calendar-query` already matches each occurrence of a repeating event; a client that asks for the occurrences expanded still gets the series.
- **Each occurrence on the dashboard and the agenda.** Today the web UI shows a repeating event once, at its next occurrence.
- **`free-busy-query`** and VAVAILABILITY (RFC 7953).
- **Accepting JSContact on PUT**, stored as vCard 4.0.

## Not planned

- **Contact Posters.** iOS keeps them in iCloud only; nothing about them reaches a CardDAV server except the avatar (`PHOTO`) and `X-SHARED-PHOTO-DISPLAY-PREF`.
- **Collection deletion over DAV.** A client that deletes a collection by mistake would empty every phone that syncs it. Remove the directory on the server instead.
