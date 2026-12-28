# Using the bot

## The bot

1. `/start` to join.
2. Write what you are looking for and it is saved (a greeting gets a joke instead). A price and a radius are picked out of the text:

   | Written | Searches |
   | :--- | :--- |
   | `iphone 13` | "iphone 13", all of Spain |
   | `kallax hasta 40`, `máx 40`, `menos de 40` | up to 40 € |
   | `moto desde 1.500`, `más de 1500` | from 1500 € |
   | `bici 100-300`, `entre 100 y 300` | 100 to 300 € |
   | `sofá en Sant Cugat` | 30 km around Sant Cugat |
   | `sofá en Sant Cugat a 10 km` | 10 km around Sant Cugat |

   The town after the last `en` is looked up on OpenStreetMap; when it is no town (`funda en piel`), it stays part of the text.
3. Optional: send a location (📎 → Location, any point on the map) to move the latest search there, 30 km unless the text said otherwise.

A listing shared from the app (`wallapop.com/item/...`) becomes a search for things like it: the first three words of its title, in its category, up to 20% dearer.

For filters the text cannot say (category, condition, brand and model), make the search on es.wallapop.com in a phone browser (typed in the address bar, so it does not jump to the app) and paste its address. Whatever is written next to it is the name, e.g. `coches top https://es.wallapop.com/search?...`

📤 opens Telegram's share sheet with a link to the bot. Whoever opens it and presses Iniciar gets a copy of the search (its filters and name, nothing else of yours) and joins the bot if they were not in it.

The menu is a single message that changes in place as you move around it (‹ Volver, ‹ Menú), so browsing adds nothing to the chat. A command, or anything you write, deletes your message and the old menu and shows the menu again at the bottom. Listing alerts stay as normal messages.

| Command | What it does |
| :--- | :--- |
| `/menu` | How many searches are active, and buttons for the rest; `/start` shows it too |
| `/nueva <search>` | Same as writing it, or pasting the address |
| `/busquedas` | One button per search (🔕 when silenced). Opening one shows where and for how much, how many listings it sent, and: open on Wallapop, 🔕 silence or 🔔 activate, 📋 the latest listings, 📤 share, ✏️ rename, 🗑 delete |
| `/ahora` | Check one search, or all, right now |
| `/vendedores` | The silenced sellers, named by their last listing, with the time left; each is a switch between silenced and 🔔 avisando, and pressing it again puts back the silence it had |
| `/baja` | Leave and delete your searches |
| `/ayuda` | Help |

Each listing arrives with its photo, price, town, the details Wallapop shows for it (year and km for a motorbike, condition, colour and material for furniture, whether it ships), and its buttons: open it, 📤 share it, and 🔕 Silenciar, which asks in the same message whether to silence that search or the seller (for a day, a week, a month or for good). A silenced seller's listings are dropped from every search of that chat, from the next listing on, even in the middle of a round. A seller with more than `WALLA_WATCH_BULK` listings in one search is asked about before their next alert (again after a week without an answer; after two, they are silenced and you are told): silence them, or keep the alerts. Until you answer, their latest listings (20 per seller) are kept aside and not sent; keeping the alerts sends them. Details already in the title are left out, and a listing whose details cannot be read is sent without them.

Each chat only sees its own searches. Up to `WALLA_MAX_USERS` chats, `WALLA_MAX_SEARCHES` searches each.
