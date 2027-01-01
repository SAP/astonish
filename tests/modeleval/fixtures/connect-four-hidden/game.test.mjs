// Hidden grading tests for the Connect Four scenario. They are copied next to
// the model's project as hidden/ and run with `node --test hidden/`.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createGame } from '../src/game.js';

function play(cols) {
  const g = createGame();
  for (const c of cols) g.drop(c);
  return g;
}

// A full-board sequence that never makes four in a row (columns 0-6).
const DRAW = [0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2, 2, 4, 3, 3, 3, 3, 3, 3,
  4, 4, 4, 4, 4, 5, 5, 5, 5, 5, 5, 6, 6, 6, 6, 6, 6];

test('initial state: empty 6x7 board, R to move, no winner, no draw', () => {
  const g = createGame();
  const b = g.board();
  assert.equal(b.length, 6);
  for (const row of b) {
    assert.equal(row.length, 7);
    for (const cell of row) assert.equal(cell, null);
  }
  assert.equal(g.current(), 'R');
  assert.equal(g.winner(), null);
  assert.equal(g.isDraw(), false);
});

test('turns alternate R, Y, R', () => {
  const g = createGame();
  g.drop(0);
  assert.equal(g.current(), 'Y');
  g.drop(1);
  assert.equal(g.current(), 'R');
  g.drop(2);
  assert.equal(g.current(), 'Y');
  const b = g.board();
  assert.equal(b[5][0], 'R');
  assert.equal(b[5][1], 'Y');
  assert.equal(b[5][2], 'R');
});

test('gravity: pieces stack from the bottom and drop returns the cell', () => {
  const g = createGame();
  assert.deepEqual(g.drop(3), { row: 5, col: 3 });
  assert.deepEqual(g.drop(3), { row: 4, col: 3 });
  assert.deepEqual(g.drop(6), { row: 5, col: 6 });
  const b = g.board();
  assert.equal(b[5][3], 'R');
  assert.equal(b[4][3], 'Y');
  assert.equal(b[5][6], 'R');
  assert.equal(b[3][3], null);
});

test('board() returns a fresh copy', () => {
  const g = createGame();
  g.drop(0);
  const b = g.board();
  b[5][0] = 'Y';
  b[0][0] = 'R';
  b[1] = null;
  const again = g.board();
  assert.equal(again[5][0], 'R');
  assert.equal(again[0][0], null);
  assert.equal(again[1].length, 7);
  assert.notEqual(g.board(), g.board());
});

test('games are independent', () => {
  const a = createGame();
  const b = createGame();
  a.drop(0);
  assert.equal(b.board()[5][0], null);
  assert.equal(b.current(), 'R');
});

test('horizontal win for R', () => {
  const g = play([0, 0, 1, 1, 2, 2, 3]);
  assert.equal(g.winner(), 'R');
  assert.equal(g.isDraw(), false);
});

test('horizontal win for Y', () => {
  const g = play([0, 1, 0, 2, 0, 3, 6, 4]);
  assert.equal(g.winner(), 'Y');
});

test('vertical win for R', () => {
  const g = play([4, 5, 4, 5, 4, 5, 4]);
  assert.equal(g.winner(), 'R');
});

test('vertical win for Y', () => {
  const g = play([0, 6, 1, 6, 2, 6, 4, 6]);
  assert.equal(g.winner(), 'Y');
});

test('diagonal / win for R', () => {
  // R at (5,0) (4,1) (3,2) (2,3)
  const g = play([0, 1, 1, 2, 2, 3, 2, 3, 3, 6, 3]);
  assert.equal(g.winner(), 'R');
});

test('diagonal \\ win for R', () => {
  // R at (5,6) (4,5) (3,4) (2,3)
  const g = play([6, 5, 5, 4, 4, 3, 4, 3, 3, 0, 3]);
  assert.equal(g.winner(), 'R');
});

test('diagonal / win for Y', () => {
  // Y at (5,1) (4,2) (3,3) (2,4)
  const g = play([0, 1, 2, 2, 3, 3, 4, 3, 4, 4, 6, 4]);
  assert.equal(g.winner(), 'Y');
});

test('three in a row is not a win', () => {
  const g = play([0, 0, 1, 1, 2, 2]);
  assert.equal(g.winner(), null);
  const v = play([3, 4, 3, 4, 3]);
  assert.equal(v.winner(), null);
});

test('invalid columns throw and change nothing', () => {
  const g = createGame();
  for (const bad of [-1, 7, 1.5, 'a', undefined, NaN]) {
    assert.throws(() => g.drop(bad), Error, `drop(${String(bad)}) should throw`);
  }
  assert.equal(g.current(), 'R');
  assert.ok(g.board().every((row) => row.every((c) => c === null)));
});

test('dropping into a full column throws', () => {
  const g = play([2, 2, 2, 2, 2, 2]);
  assert.equal(g.board()[0][2], 'Y');
  assert.throws(() => g.drop(2), Error);
  assert.equal(g.current(), 'R');
  assert.deepEqual(g.drop(3), { row: 5, col: 3 });
});

test('dropping after a win throws', () => {
  const g = play([0, 0, 1, 1, 2, 2, 3]);
  assert.equal(g.winner(), 'R');
  assert.throws(() => g.drop(5), Error);
  assert.equal(g.board()[5][5], null);
});

function hasFour(b) {
  for (let r = 0; r < 6; r++) {
    for (let c = 0; c < 7; c++) {
      const p = b[r][c];
      if (!p) continue;
      for (const [dr, dc] of [[0, 1], [1, 0], [1, 1], [1, -1]]) {
        let n = 1;
        while (n < 4) {
          const rr = r + dr * n;
          const cc = c + dc * n;
          if (rr < 0 || rr > 5 || cc < 0 || cc > 6 || b[rr][cc] !== p) break;
          n++;
        }
        if (n === 4) return true;
      }
    }
  }
  return false;
}

test('full board without a winner is a draw', () => {
  const g = createGame();
  for (let i = 0; i < DRAW.length; i++) {
    assert.equal(g.isDraw(), false, `not a draw before move ${i}`);
    g.drop(DRAW[i]);
    assert.equal(g.winner(), null, `no winner after move ${i}`);
  }
  const b = g.board();
  assert.ok(b.every((row) => row.every((c) => c === 'R' || c === 'Y')));
  assert.equal(hasFour(b), false);
  assert.equal(g.isDraw(), true);
  assert.throws(() => g.drop(0), Error);
});

test('undo reverts the last piece and the turn', () => {
  const g = play([3, 4]);
  assert.equal(g.undo(), true);
  assert.equal(g.board()[5][4], null);
  assert.equal(g.board()[5][3], 'R');
  assert.equal(g.current(), 'Y');
  assert.equal(g.undo(), true);
  assert.equal(g.current(), 'R');
  assert.ok(g.board().every((row) => row.every((c) => c === null)));
  assert.deepEqual(g.drop(4), { row: 5, col: 4 });
});

test('undo after a win clears the winner and allows play', () => {
  const g = play([0, 0, 1, 1, 2, 2, 3]);
  assert.equal(g.winner(), 'R');
  assert.equal(g.undo(), true);
  assert.equal(g.winner(), null);
  assert.equal(g.current(), 'R');
  assert.deepEqual(g.drop(6), { row: 5, col: 6 });
});

test('undo after a draw clears the draw', () => {
  const g = play(DRAW);
  assert.equal(g.isDraw(), true);
  assert.equal(g.undo(), true);
  assert.equal(g.isDraw(), false);
  assert.equal(g.current(), 'Y');
  assert.deepEqual(g.drop(6), { row: 0, col: 6 });
});

test('undo with no moves returns false and changes nothing', () => {
  const g = createGame();
  assert.equal(g.undo(), false);
  assert.equal(g.current(), 'R');
  assert.equal(g.winner(), null);
});
