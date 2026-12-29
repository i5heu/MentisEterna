import {
    cloneGroceryItems,
    createEmptyGroceryItem,
    effectivePantryGroceryItem,
    formatGroceryCategoryLabel,
    formatGroceryItemLine,
    groupEditableGroceryItems,
    groupPastListItems,
    mergeGroceryItems,
    pantryIngredientSelectionKey,
    sanitizeGroceryItemsForSave,
    serializeGroceryItems,
} from "../grocery.js";

describe("grocery grouping", () => {
    it("normalizes categories and preserves editable row indexes", () => {
        const items = [
            { category: "vegetables", name: "Carrot" },
            { category: "vegetables", name: "Potato" },
            { category: "unknown", name: "Soap" },
        ];

        expect(formatGroceryCategoryLabel(" CHILLED & DELI ")).toBe(
            "Chilled & Deli",
        );
        expect(formatGroceryCategoryLabel("unknown")).toBe("Other");
        expect(groupEditableGroceryItems(items)).toEqual([
            {
                category: "vegetables",
                items: [
                    { item: items[0], index: 0 },
                    { item: items[1], index: 1 },
                ],
            },
            {
                category: "other",
                items: [{ item: items[2], index: 2 }],
            },
        ]);
    });

    it("sorts past-list items without mutating the input", () => {
        const items = [
            { category: "other", name: "Z" },
            { category: "fruit", name: "Apple" },
            { category: "vegetables", name: "b" },
            { category: "vegetables", name: "A" },
        ];
        const snapshot = JSON.parse(JSON.stringify(items));

        const groups = groupPastListItems(items);
        expect(
            groups.map((group) => ({
                category: group.category,
                names: group.items.map((item) => item.name),
            })),
        ).toEqual([
            { category: "vegetables", names: ["A", "b"] },
            { category: "fruit", names: ["Apple"] },
            { category: "other", names: ["Z"] },
        ]);
        expect(items).toEqual(snapshot);
    });
});

describe("grocery item normalization", () => {
    it("creates empty items and clones only the persisted fields", () => {
        expect(createEmptyGroceryItem()).toEqual({
            category: "other",
            name: "",
            amount: "",
            unit: "",
        });
        expect(
            cloneGroceryItems([
                {
                    category: "unknown",
                    name: "Carrot",
                    amount: "2",
                    unit: "kg",
                    ignored: true,
                },
            ]),
        ).toEqual([
            { category: "other", name: "Carrot", amount: "2", unit: "kg" },
        ]);
    });

    it("serializes trimmed items and omits completely blank rows", () => {
        expect(
            serializeGroceryItems([
                {
                    category: "unknown",
                    name: " Carrot ",
                    amount: " 2 ",
                    unit: " kg ",
                },
                { name: " ", amount: "", unit: "" },
            ]),
        ).toBe(
            JSON.stringify([
                {
                    category: "other",
                    name: "Carrot",
                    amount: "2",
                    unit: "kg",
                },
            ]),
        );
    });

    it("sanitizes and sorts saved items and rejects nameless amounts", () => {
        const sanitized = sanitizeGroceryItemsForSave([
            { category: "other", name: " Soap ", amount: " 2 ", unit: " pcs " },
            {
                category: "vegetables",
                name: " Carrot ",
                amount: " 1 ",
                unit: " kg ",
            },
            { category: "other", name: "", amount: "", unit: "" },
        ]);

        expect(sanitized).toEqual([
            {
                category: "vegetables",
                name: "Carrot",
                amount: "1",
                unit: "kg",
            },
            { category: "other", name: "Soap", amount: "2", unit: "pcs" },
        ]);
        expect(() =>
            sanitizeGroceryItemsForSave([
                { name: "", amount: "2", unit: "kg" },
            ]),
        ).toThrow("Each grocery list item needs a name.");
    });
});

describe("pantry grocery items", () => {
    const flour = {
        name: " Flour ",
        grocery_category: "baking",
        amount: "1500",
        unit: "g",
        non_metric_amount: "3",
        non_metric_unit: "cup",
        metric_validated: true,
    };

    it("uses normalized metric values only when validation allows them", () => {
        expect(effectivePantryGroceryItem(flour)).toEqual({
            category: "other",
            name: "Flour",
            amount: "1.5",
            unit: "kg",
        });
        expect(
            effectivePantryGroceryItem({ ...flour, metric_validated: false }),
        ).toEqual({
            category: "other",
            name: "Flour",
            amount: "3",
            unit: "cup",
        });
        expect(formatGroceryItemLine(flour)).toBe("1.5 kg");
        expect(formatGroceryItemLine({ name: "Salt" })).toBe("No amount set");
    });

    it("builds stable selection keys and merges compatible metric amounts", () => {
        expect(pantryIngredientSelectionKey({ id: 7, name: "Salt" }, 0)).toBe(
            "id:7",
        );
        expect(pantryIngredientSelectionKey({ name: " Salt " }, 2)).toBe(
            "idx:2:Salt",
        );

        expect(
            mergeGroceryItems(
                [
                    {
                        category: "vegetables",
                        name: "Carrot",
                        amount: "500",
                        unit: "g",
                    },
                ],
                [
                    {
                        category: "vegetables",
                        name: "carrot",
                        amount: "0.75",
                        unit: "kg",
                    },
                    {
                        category: "other",
                        name: "Soap",
                        amount: "2",
                        unit: "pcs",
                    },
                    { category: "other", name: " ", amount: "1", unit: "pcs" },
                ],
            ),
        ).toEqual([
            {
                category: "vegetables",
                name: "Carrot",
                amount: "1.25",
                unit: "kg",
            },
            { category: "other", name: "Soap", amount: "2", unit: "pcs" },
        ]);
    });

    it("adds numeric amounts sharing a non-metric unit", () => {
        expect(
            mergeGroceryItems(
                [{ category: "other", name: "Rice", amount: "1", unit: "cup" }],
                [{ category: "other", name: "Rice", amount: "2", unit: "cup" }],
            ),
        ).toEqual([
            { category: "other", name: "Rice", amount: "3", unit: "cup" },
        ]);
    });
});
