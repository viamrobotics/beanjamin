import { test } from "node:test";
import assert from "node:assert/strict";
import {
  orderLabel,
  orderParts,
  splitDrink,
  spokenOrder,
  unavailableDrinksOf,
} from "./drinks";
import type { MenuStatus } from "../lib/viamClient";

// A menu with every drink the machine knows available, except those named.
function menuWithout(...unavailable: string[]): MenuStatus {
  const ids = [
    "espresso",
    "lungo",
    "iced_coffee",
    "iced_latte",
    "americano",
    "hot_water",
    "hot_chocolate",
  ];
  return {
    drinks: ids.map((id) => ({ id, available: !unavailable.includes(id) })),
    beans: ["regular"],
    milks: [],
    spices: [],
  };
}

// An 86'd drink must grey out on its own, without taking its neighbours with
// it, and a drink the machine stopped listing must not stay orderable.
test("the menu decides which grid drinks are unavailable", () => {
  assert.deepEqual(unavailableDrinksOf({ menu: menuWithout() }), []);
  assert.deepEqual(unavailableDrinksOf({ menu: menuWithout("iced_latte") }), [
    "iced_latte",
  ]);
  const unlisted = menuWithout();
  unlisted.drinks = unlisted.drinks.filter((d) => d.id !== "hot_chocolate");
  unlisted.drinks.push({ id: "matcha", available: true });
  assert.deepEqual(unavailableDrinksOf({ menu: unlisted }), ["hot_chocolate"]);
});

// A kiosk that updates before the coffee module must still take orders.
test("with no menu, nothing is unavailable", () => {
  assert.deepEqual(unavailableDrinksOf({}), []);
});

// A new array on every poll would re-render the drink screen every second.
test("equal menus give the same array", () => {
  assert.equal(
    unavailableDrinksOf({ menu: menuWithout("iced_latte") }),
    unavailableDrinksOf({ menu: menuWithout("iced_latte") }),
  );
});

test("legacy decaf ids split into a drink and beans", () => {
  assert.deepEqual(splitDrink("decaf"), { drink: "espresso", beans: "decaf" });
  assert.deepEqual(splitDrink("decaf_lungo", "decaf"), {
    drink: "lungo",
    beans: "decaf",
  });
  assert.deepEqual(splitDrink("lungo", "light_roast"), {
    drink: "lungo",
    beans: "light_roast",
  });
  assert.deepEqual(splitDrink("espresso"), {
    drink: "espresso",
    beans: "regular",
  });
});

test("order labels put non-regular beans after the drink", () => {
  assert.equal(orderLabel("espresso"), "Espresso");
  assert.equal(orderLabel("espresso", "regular"), "Espresso");
  assert.equal(orderLabel("lungo", "light_roast"), "Lungo, light roast");
  assert.equal(orderLabel("decaf_lungo", "decaf"), "Lungo, decaf");
  assert.equal(orderLabel("decaf"), "Espresso, decaf");
  assert.equal(
    orderLabel("iced_coffee", "dark_roast"),
    "Iced Coffee, dark roast",
  );
  assert.deepEqual(orderParts("lungo", "decaf"), {
    drink: "Lungo",
    beans: "decaf",
    milk: null,
    spice: null,
  });
  assert.deepEqual(orderParts("lungo"), {
    drink: "Lungo",
    beans: null,
    milk: null,
    spice: null,
  });
});

test("order labels name the milk only for a drink with a milk choice", () => {
  assert.equal(
    orderLabel("iced_latte", "regular", "oat"),
    "Iced Latte, oat milk",
  );
  assert.equal(
    orderLabel("iced_latte", "decaf", "oat"),
    "Iced Latte, decaf, oat milk",
  );
  assert.equal(orderLabel("iced_latte", "regular", ""), "Iced Latte");
  assert.equal(orderLabel("iced_coffee", "regular", "oat"), "Iced Coffee");
});

test("order labels name the spice only for a drink that takes one", () => {
  assert.equal(
    orderLabel("iced_latte", "regular", "oat", "cinnamon"),
    "Iced Latte, oat milk, cinnamon",
  );
  assert.equal(
    orderLabel("iced_latte", "regular", "oat", ""),
    "Iced Latte, oat milk",
  );
  assert.equal(orderLabel("espresso", "regular", "", "cinnamon"), "Espresso");
});

test("hot water is labeled without beans", () => {
  assert.equal(orderLabel("hot_water", "decaf"), "Hot Water");
  assert.equal(orderLabel("hot_chocolate", "decaf"), "Hot Chocolate");
  assert.equal(spokenOrder("hot_chocolate"), "hot chocolate");
  assert.equal(spokenOrder("hot_water", "decaf"), "hot water");
  assert.equal(orderLabel("americano", "decaf"), "Americano, decaf");
});

test("spoken orders read naturally", () => {
  assert.equal(spokenOrder("lungo", "light_roast"), "light roast lungo");
  assert.equal(spokenOrder("espresso"), "espresso");
  assert.equal(spokenOrder("decaf"), "decaf espresso");
  assert.equal(
    spokenOrder("iced_latte", "decaf", "oat"),
    "decaf iced latte with oat milk",
  );
  assert.equal(
    spokenOrder("iced_latte", "regular", "oat", "nutmeg"),
    "iced latte with oat milk and a dash of nutmeg",
  );
});
