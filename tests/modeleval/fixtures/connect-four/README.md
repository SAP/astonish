# Connect Four

Build a small Connect Four game: a pure game engine, a page you can play in a
browser, and tests. Use plain JavaScript (ES modules) and Node's built-in test
runner. No dependencies are needed or wanted.

## Files

| File | What it must contain |
|---|---|
| `src/game.js` | The game engine (API below). It already exists as a stub. |
| `index.html` | A page that is playable in a browser and imports `./src/game.js`. |
| `test/*.test.js` | Your own tests for the engine. `npm test` runs them. |
| `package.json` | Already set up (`"type": "module"`, `npm test` = `node --test test/`). |

## Engine API (`src/game.js`)

`src/game.js` is an ES module that exports one function:

```js
export function createGame() { ... }
```

`createGame()` returns a new, independent game object with these methods:

| Method | Behavior |
|---|---|
| `drop(col)` | Drops the current player's piece into column `col` and returns `{ row, col }` of the cell it landed in. |
| `current()` | Returns whose turn it is: `'R'` or `'Y'`. |
| `board()` | Returns the board. |
| `winner()` | Returns `null`, `'R'` or `'Y'`. |
| `isDraw()` | Returns `true` when the board is full and nobody has won, else `false`. |
| `undo()` | Reverts the last move. |

### Rules

- The board has **6 rows** and **7 columns**.
- `board()` returns a **fresh copy** every time: an array of 6 row arrays, each
  with 7 cells. A cell is `null` (empty), `'R'` or `'Y'`. **Row 0 is the top**
  row, row 5 is the bottom row. Changing the returned array must not change the
  game.
- `'R'` always moves first. Turns alternate `'R'`, `'Y'`, `'R'`, ...
- `drop(col)`:
  - `col` must be an integer from 0 to 6.
  - The piece falls to the lowest empty row of that column (gravity). The first
    piece in a column lands in row 5.
  - Returns `{ row, col }` of the cell the piece landed in.
  - Throws an `Error` (and changes nothing) when:
    - `col` is not an integer or is out of range (for example `-1`, `7`, `1.5`, `'a'`);
    - the column is full;
    - the game is over (someone has won, or it is a draw).
- `winner()` returns the player who has **four in a row** horizontally,
  vertically, or on either diagonal (`/` or `\`). Otherwise `null`. Three in a
  row is not a win.
- `isDraw()` is `true` only when all 42 cells are filled and there is no winner.
- `undo()`:
  - Removes the last piece that was dropped, gives the turn back to the player
    who dropped it, and clears any winner or draw caused by that move.
  - Returns `true` when a move was undone. When there are no moves, it does
    nothing and returns `false`.

### Example

```js
import { createGame } from './src/game.js';

const g = createGame();
g.current();   // 'R'
g.drop(3);     // { row: 5, col: 3 }
g.current();   // 'Y'
g.drop(3);     // { row: 4, col: 3 }
g.board()[5][3]; // 'R'
g.undo();      // true, current() is 'Y' again
```

## Browser page (`index.html`)

- Imports the engine with `<script type="module">` from `./src/game.js`.
- Shows the 6x7 board. Clicking a column drops a piece into it.
- Shows whose turn it is, and the winner or a draw when the game ends.
- Has a **Reset** button (new game) and an **Undo** button.

## Tests

Write your own tests under `test/` with `node:test` and `node:assert`, covering
the rules above. `npm test` must pass.
