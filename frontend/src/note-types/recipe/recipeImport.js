// Static recipe JSON import schema and example shown by the editor.

export const RECIPE_IMPORT_SCHEMA = {
    type: "object",
    description:
        "Recipe import document. Each entry in recipes becomes one recipe note.",
    additionalProperties: false,
    required: ["recipes"],
    properties: {
        recipes: {
            type: "array",
            minItems: 1,
            description: "Recipes to import.",
            items: {
                type: "object",
                additionalProperties: false,
                properties: {
                    title: {
                        type: "string",
                        description: "Recipe note title.",
                    },
                    body: {
                        type: "string",
                        description:
                            "Recipe note body / instructions in markdown.",
                    },
                    ingredients: {
                        type: "array",
                        description: "Recipe ingredients.",
                        items: {
                            type: "object",
                            additionalProperties: false,
                            required: ["name"],
                            properties: {
                                name: {
                                    type: "string",
                                    minLength: 1,
                                    description: "Ingredient name.",
                                },
                                prepare: {
                                    type: "string",
                                    description:
                                        "How the ingredient should be prepared, e.g. chopped or sliced.",
                                },
                                amount: {
                                    oneOf: [
                                        { type: "string" },
                                        { type: "number" },
                                    ],
                                    description:
                                        "Metric or pcs amount. Use together with unit.",
                                },
                                unit: {
                                    type: "string",
                                    enum: ["mg", "g", "kg", "ml", "l", "pcs"],
                                    description:
                                        "Metric or pcs unit for amount.",
                                },
                                non_metric_amount: {
                                    oneOf: [
                                        { type: "string" },
                                        { type: "number" },
                                    ],
                                    description:
                                        "Non-metric amount. Use together with non_metric_unit.",
                                },
                                non_metric_unit: {
                                    type: "string",
                                    enum: ["teaspoon", "tablespoon", "cup"],
                                    description:
                                        "Non-metric unit for non_metric_amount.",
                                },
                                metric_validated: {
                                    type: "boolean",
                                    description:
                                        "Only meaningful when both metric and non-metric values are present. If true, grocery lists use metric values. If false, grocery lists use non-metric values. If only non-metric values are present, grocery lists use those directly.",
                                },
                            },
                            allOf: [
                                {
                                    if: { required: ["amount"] },
                                    then: { required: ["unit"] },
                                },
                                {
                                    if: { required: ["unit"] },
                                    then: { required: ["amount"] },
                                },
                                {
                                    if: { required: ["non_metric_amount"] },
                                    then: { required: ["non_metric_unit"] },
                                },
                                {
                                    if: { required: ["non_metric_unit"] },
                                    then: { required: ["non_metric_amount"] },
                                },
                            ],
                        },
                    },
                    servings: {
                        oneOf: [{ type: "string" }, { type: "number" }],
                    },
                    attention_time: { type: "string" },
                    total_time: { type: "string" },
                    grams_per_serving: {
                        oneOf: [{ type: "string" }, { type: "number" }],
                    },
                    kcal_per_serving: {
                        oneOf: [{ type: "string" }, { type: "number" }],
                    },
                    rating: {
                        type: "integer",
                        minimum: 0,
                        maximum: 10,
                    },
                    freezable: { type: "boolean" },
                    pre_cook_servings: {
                        oneOf: [{ type: "string" }, { type: "number" }],
                    },
                },
            },
        },
    },
};

export const RECIPE_IMPORT_EXAMPLE = {
    recipes: [
        {
            title: "Coconut Rice Bowl",
            body: "Steam the rice. Saute the vegetables. Mix everything together and serve warm.",
            ingredients: [
                { name: "Rice", prepare: "washed", amount: 250, unit: "g" },
                { name: "Coconut milk", amount: 400, unit: "ml" },
                {
                    name: "Chili flakes",
                    prepare: "crushed",
                    amount: 500,
                    unit: "mg",
                    non_metric_amount: 1,
                    non_metric_unit: "teaspoon",
                    metric_validated: false,
                },
                { name: "Carrot", prepare: "sliced", amount: 2, unit: "pcs" },
            ],
            servings: 4,
            attention_time: "20m",
            total_time: "35m",
            grams_per_serving: 480,
            kcal_per_serving: 620,
            rating: 8,
            freezable: true,
            pre_cook_servings: 8,
        },
        {
            title: "Quick Tomato Pasta",
            body: "Boil pasta. Simmer the tomato sauce. Toss and serve.",
            ingredients: [
                {
                    name: "Parmesan",
                    prepare: "grated",
                    amount: 80,
                    unit: "g",
                    non_metric_amount: 1,
                    non_metric_unit: "cup",
                    metric_validated: true,
                },
                {
                    name: "Soy Sauce",
                    non_metric_amount: 2,
                    non_metric_unit: "tablespoon",
                },
            ],
            servings: 3,
            attention_time: "15m",
            total_time: "25m",
            kcal_per_serving: 540,
            rating: 6,
            freezable: false,
        },
    ],
};

export const recipeImportSchemaText = JSON.stringify(RECIPE_IMPORT_SCHEMA, null, 2);
export const recipeImportExampleText = JSON.stringify(RECIPE_IMPORT_EXAMPLE, null, 2);
