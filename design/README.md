# Дизайн-риг

Лёгкие макеты экранов td-alerts до кода: один экран — один небольшой файл. Публикуется одним Claude Artifact
(`ARTIFACT_URL`), при правке перезаливается только изменённый файл. Движок рига взят из `eventory-design`.
Сам продукт — в [web/](../web/README.md), здесь только макеты.
Сценарии, состояния и их ключи — в [docs/use-cases.md](../docs/use-cases.md): риг ссылается на карточки по id и не
пересказывает их. Итерации ведём на русском, интерфейс макета — английский.

```
src/index.html, shell.js      оболочка: экраны, варианты, комментарии, брейкдаун, план (меняется редко)
src/tokens.css                цвета и шрифты кабинета Twelve Data, имена как в shadcn; тема одна, светлая
src/ui.css                    детали продукта: .btn .link .cells .cell .stat .ticker .badge .input .field .seg .note .num
src/desk.css                  стили экранов, без Tailwind
src/kit.css                   вид самого инструмента, оверлеи, движение
src/manifest.json             экраны: id, title, group, layout?, choice?, variants?
src/plan.json                 план экранов: «в очереди», «в работе», «ждёт согласования», «согласован»
src/screens/<id>.html         экран на Tailwind-классах; в конце может быть <script>
src/layouts/<имя>.html        общая обвязка; экран встаёт в [data-slot]
src/partials/desk.js          все экраны одним модулем поверх api; httpApi в нём ходит в настоящий движок
src/partials/mock.js          движок в памяти и состояния по ключам карточек (список «Состояние макета» сверху)
src/breakdown/<id>.json       goal, cases, take, skip, extend, tradeoffs, open, refs; картинки в breakdown/img/
tools/shots.cjs               скриншоты экрана во всех вариантах
```

**Вид держим как можно ближе к кабинету Twelve Data** (`twelvedata.com/account`): значения берём из его CSS, а не на глаз
(измеренное — в `tokens.css` и `ui.css`). Чего в кабинете нет, ищем в Mobbin. Пароли и ключи в риг не пишем, на снимках кабинета
прячем ключ API.

`breakdown/img/` не коммитим: это чужие скриншоты, а репозиторий сдаётся публично.

## Добавить экран
1. `src/screens/<id>.html` и запись в `src/manifest.json`.
2. `src/breakdown/<id>.json`; `cases` — номера карточек. `refs`: `[{ "title", "source", "url", "image", "take": [], "skip": [] }]`.
3. Статус в `src/plan.json` (id пункта равен id экрана).
4. `node tools/shots.cjs <id> <папка> [высота]`: снимки просмотреть глазами, ошибок консоли быть не должно.

Варианты: `choice` (что выбираем) и `variants`: `[{ "id", "title", "note", "layout"?, "file"? }]`, где `note` — чем вариант
отличается и чем платим. Адрес: `#<id>--<вариант>`, клавиши 1–3.

## Атрибуты экрана
| Атрибут | Действие |
|---|---|
| `data-go="<id>"` | перейти на экран; `data-dir="back"` назад, `"fade"` растворением |
| `data-open="<id>"` | открыть `<section id hidden data-overlay="dialog">` или `"panel"` |
| `data-close` | закрыть диалог или панель |
| `data-toast="текст"` | показать тост |
| `data-nav="<имя>"` | в обвязке: `aria-current` у активного раздела |

Скрипт экрана получает `rig = { root, go, open, toast }`. Цвета только токенами. Элементам полезен `id`: на нём держится
привязка комментария.

## Порядок
Карточка согласована → референсы → варианты → выбор владельца → ревью (`REVIEW.md`) → «согласован» → код.
Сборщику экрана: `COMPOSE.md`. Комментарии лежат в базе артефакта, коллекция `comments`
(`screen`, `variant`, `selector`, `label`, `text`, `author`, `createdAt`, `status`).
