<template>
    <div class="overview-dashboard">
        <h3>Recipe Overview</h3>

        <div class="overview-actions-row">
            <div class="overview-actions-group">
                <button
                    v-if="pantryRecipe"
                    class="btn-ghost btn-sm"
                    :disabled="creatingPantryRecipe || printingPantry"
                    @click="printPantryStaples"
                >
                    {{
                        printingPantry
                            ? "Printing Pantry..."
                            : "Print Pantry Staples"
                    }}
                </button>
                <button
                    v-if="pantryRecipe"
                    class="btn-ghost btn-sm"
                    @click="$emit('selectNote', pantryRecipe.note_id)"
                >
                    View Pantry Staples
                </button>
                <button
                    v-if="pantryRecipe"
                    class="btn-ghost btn-sm"
                    :disabled="
                        !latestList || loadingPantry || savingCurrentList
                    "
                    @click="openPantryModal"
                >
                    Add Pantry Staples
                </button>
                <button
                    v-else
                    class="btn-amber btn-sm"
                    :disabled="creatingPantryRecipe"
                    @click="createPantryStaplesRecipe"
                >
                    {{
                        creatingPantryRecipe
                            ? "Creating Pantry Staples..."
                            : "Create Pantry Staples Recipe"
                    }}
                </button>
                <button
                    v-if="unvalidIngredients.length > 0"
                    class="btn-ghost btn-sm"
                    @click="showUnvalidModal = true"
                >
                    Unvalid Ingredients ({{ unvalidIngredients.length }})
                </button>
            </div>
        </div>

        <div
            v-if="actionErrorMessage || actionPreviewText"
            class="action-feedback"
        >
            <p v-if="actionErrorMessage" class="action-error">
                {{ actionErrorMessage }}
            </p>
            <div v-if="actionPreviewText" class="action-preview">
                <div class="action-preview-title">Printer Preview</div>
                <pre class="action-preview-box">{{ actionPreviewText }}</pre>
            </div>
        </div>

        <!-- Recipe selection list -->
        <div class="recipe-selection-section">
            <div class="recipe-selection-header">
                <h4>Select Recipes ({{ selectedRecipeIds.length }})</h4>
                <button
                    v-if="selectedRecipeIds.length > 0"
                    class="btn-ghost btn-sm"
                    @click="selectedRecipeIds = []"
                >
                    Deselect All
                </button>
            </div>
            <p v-if="!selectableRecipes.length" class="empty-hint">
                No recipe notes found. Create notes with type "recipe" first.
            </p>
            <div v-else class="recipe-select-list">
                <div
                    v-for="r in selectableRecipes"
                    :key="r.note_id"
                    class="recipe-select-row"
                >
                    <img
                        v-if="safeThumbnailSrc(r.thumbnail_url)"
                        :src="safeThumbnailSrc(r.thumbnail_url)"
                        :alt="`${r.title} thumbnail`"
                        class="recipe-thumbnail"
                        loading="lazy"
                    />
                    <label class="recipe-checkbox-label">
                        <input
                            type="checkbox"
                            :value="r.note_id"
                            v-model="selectedRecipeIds"
                            class="recipe-checkbox"
                        />
                        <div class="recipe-select-main">
                            <span class="recipe-select-title">{{
                                r.title
                            }}</span>
                            <span class="recipe-rating"
                                >{{ formatRatingStars(r.rating) }}
                                {{ normalizeRating(r.rating) }}/10</span
                            >
                            <span class="recipe-select-count"
                                >{{ r.ingredient_count }} ingredients</span
                            >
                        </div>
                    </label>
                    <div class="recipe-row-right">
                        <span
                            v-if="r.in_recent_list"
                            class="recent-badge"
                            title="Used in a grocery list within the last 3 weeks"
                            >&#x1F552; Recent</span
                        >
                        <label
                            v-if="r.freezable && r.pre_cook_servings"
                            class="precook-checkbox-label"
                            :title="`Pre-cook ${r.pre_cook_servings} servings instead of scaling by people`"
                        >
                            <input
                                type="checkbox"
                                :checked="preCookRecipeIds.has(r.note_id)"
                                :disabled="
                                    !selectedRecipeIds.includes(r.note_id)
                                "
                                @change="togglePreCookRecipe(r.note_id)"
                                class="recipe-checkbox"
                            />
                            <span class="precook-label">Pre-cook</span>
                        </label>
                        <button
                            class="btn-ghost btn-sm"
                            @click="$emit('selectNote', r.note_id)"
                        >
                            View
                        </button>
                    </div>
                </div>
            </div>
        </div>

        <!-- Configuration -->
        <div class="config-section">
            <div class="config-row-inline">
                <label class="config-label-inline">
                    <span>People:</span>
                    <input
                        type="number"
                        v-model.number="configPeople"
                        min="1"
                        max="100"
                        class="config-input-num"
                    />
                </label>
                <span class="config-hint"
                    >Each recipe's serving size is scaled to fit (pre-cook
                    recipes use their own serving size)</span
                >
            </div>
        </div>

        <!-- Generate button -->
        <div class="generate-section">
            <button
                class="btn-amber"
                :disabled="generatingList || selectedRecipeIds.length === 0"
                @click="generateGroceryList"
            >
                {{
                    generatingList
                        ? "Generating..."
                        : `Generate Grocery List (${selectedRecipeIds.length} recipes${
                              preCookRecipeIds.size > 0
                                  ? `, ${preCookRecipeIds.size} pre-cook`
                                  : ""
                          } for ${configPeople} ${configPeople === 1 ? "person" : "people"})`
                }}
            </button>
            <p v-if="selectedRecipeIds.length === 0" class="config-hint">
                Select at least one recipe above to generate a grocery list.
            </p>
        </div>

        <!-- Latest grocery list result -->
        <div v-if="latestList" class="grocery-list-current">
            <div class="current-list-header">
                <h4>
                    Latest Grocery List
                    <span class="list-meta"
                        >({{ latestList.num_people }}p)</span
                    >
                </h4>
                <div class="current-list-actions">
                    <button
                        class="btn-ghost btn-sm btn-print"
                        :disabled="
                            printingListId === latestList.id ||
                            savingCurrentList ||
                            generatingList
                        "
                        @click="printGroceryList(latestList.id)"
                    >
                        {{ printingListId === latestList.id ? "..." : "🖨" }}
                    </button>
                    <button
                        class="btn-ghost btn-sm"
                        :disabled="savingCurrentList"
                        @click="addCurrentListItem"
                    >
                        Add Item
                    </button>
                    <button
                        v-if="currentListDirty"
                        class="btn-ghost btn-sm"
                        :disabled="savingCurrentList"
                        @click="hydrateCurrentListDraft"
                    >
                        Reset
                    </button>
                    <button
                        class="btn-amber btn-sm"
                        :disabled="savingCurrentList || !currentListDirty"
                        @click="saveCurrentGroceryList()"
                    >
                        {{ savingCurrentList ? "Saving..." : "Save Changes" }}
                    </button>
                </div>
            </div>
            <div
                v-if="latestList.recipe_names && latestList.recipe_names.length"
                class="list-recipes"
            >
                Recipes: {{ latestList.recipe_names.join(", ") }}
            </div>
            <p v-if="currentListDirty" class="current-list-hint">
                Save your changes before printing so the printer uses the latest
                grocery list.
            </p>
            <table class="ingredient-table ingredient-table-editable">
                <thead>
                    <tr>
                        <th>Item</th>
                        <th>Amount</th>
                        <th>Unit</th>
                        <th class="item-actions-col">Actions</th>
                    </tr>
                </thead>
                <tbody>
                    <template
                        v-for="group in groupedEditableLatestListItems"
                        :key="`current-${group.category}`"
                    >
                        <tr class="category-group-row">
                            <td colspan="4">
                                {{ formatGroceryCategoryLabel(group.category) }}
                            </td>
                        </tr>
                        <tr
                            v-for="entry in group.items"
                            :key="`${latestList.id}-${entry.index}`"
                        >
                            <td>
                                <input
                                    v-model="entry.item.name"
                                    class="grocery-input"
                                    placeholder="Item name"
                                />
                            </td>
                            <td>
                                <input
                                    v-model="entry.item.amount"
                                    class="grocery-input"
                                    placeholder="Amount"
                                />
                            </td>
                            <td>
                                <input
                                    v-model="entry.item.unit"
                                    class="grocery-input"
                                    placeholder="Unit"
                                />
                            </td>
                            <td class="item-row-actions">
                                <button
                                    class="btn-ghost btn-sm btn-delete-row"
                                    :disabled="savingCurrentList"
                                    @click="removeCurrentListItem(entry.index)"
                                >
                                    ✕
                                </button>
                            </td>
                        </tr>
                    </template>
                    <tr v-if="editableLatestListItems.length === 0">
                        <td colspan="4" class="empty-table-cell">
                            No items yet. Add items manually or from Pantry
                            Staples.
                        </td>
                    </tr>
                </tbody>
            </table>
        </div>

        <!-- Past grocery lists -->
        <div v-if="pastLists.length > 0" class="past-lists-section">
            <h4>Past Grocery Lists</h4>
            <div v-for="gl in pastLists" :key="gl.id" class="past-list-card">
                <div class="past-list-header">
                    <span class="past-list-date">{{
                        formatDate(gl.generated_at)
                    }}</span>
                    <span class="past-list-config"
                        >{{ gl.num_people }}p &mdash;
                        {{ gl.items ? gl.items.length : 0 }} items</span
                    >
                    <span class="past-list-recipes">{{
                        gl.recipe_names
                            ? gl.recipe_names.join(", ")
                            : gl.recipe_ids
                              ? gl.recipe_ids.length + " recipes"
                              : "0 recipes"
                    }}</span>
                    <button
                        class="btn-ghost btn-sm btn-toggle"
                        @click="togglePastList(gl.id)"
                    >
                        {{ expandedLists.has(gl.id) ? "▾" : "▸" }}
                    </button>
                    <button
                        class="btn-ghost btn-sm btn-print"
                        :disabled="printingListId === gl.id"
                        @click="printGroceryList(gl.id)"
                    >
                        {{ printingListId === gl.id ? "..." : "🖨" }}
                    </button>
                    <button
                        class="btn-ghost btn-sm btn-delete"
                        :disabled="deletingListId === gl.id"
                        @click="deleteGroceryList(gl.id)"
                    >
                        {{ deletingListId === gl.id ? "..." : "✕" }}
                    </button>
                </div>
                <div v-if="expandedLists.has(gl.id)" class="past-list-items">
                    <table class="ingredient-table">
                        <thead>
                            <tr>
                                <th>Item</th>
                                <th>Amount</th>
                                <th>Unit</th>
                            </tr>
                        </thead>
                        <tbody>
                            <template
                                v-for="group in groupPastListItems(gl.items)"
                                :key="`${gl.id}-${group.category}`"
                            >
                                <tr class="category-group-row">
                                    <td colspan="3">
                                        {{
                                            formatGroceryCategoryLabel(
                                                group.category,
                                            )
                                        }}
                                    </td>
                                </tr>
                                <tr
                                    v-for="(item, idx) in group.items"
                                    :key="`${gl.id}-${group.category}-${idx}`"
                                >
                                    <td>{{ item.name }}</td>
                                    <td>{{ item.amount }}</td>
                                    <td>{{ item.unit }}</td>
                                </tr>
                            </template>
                        </tbody>
                    </table>
                </div>
            </div>
        </div>

        <div
            v-if="showPantryModal"
            class="recipe-modal-overlay"
            @click.self="closePantryModal"
        >
            <div class="recipe-modal pantry-modal">
                <div class="recipe-modal-header">
                    <div>
                        <h4>Pantry Staples</h4>
                        <p class="recipe-modal-hint pantry-modal-hint">
                            Select the staples that are missing and add them to
                            the current grocery list.
                        </p>
                    </div>
                    <button class="btn-ghost btn-sm" @click="closePantryModal">
                        ✕
                    </button>
                </div>

                <p v-if="!latestList" class="recipe-modal-hint">
                    Generate a grocery list first so Pantry Staples can be added
                    to it.
                </p>
                <p v-else-if="loadingPantry" class="empty-hint">
                    Loading Pantry Staples...
                </p>
                <p v-else-if="!pantryIngredientRows.length" class="empty-hint">
                    The Pantry Staples recipe has no ingredients yet. Open the
                    recipe and add some staples first.
                </p>
                <div v-else class="pantry-list">
                    <label
                        v-for="(item, idx) in pantryIngredientRows"
                        :key="pantryIngredientSelectionKey(item, idx)"
                        class="pantry-item"
                    >
                        <input
                            type="checkbox"
                            :value="pantryIngredientSelectionKey(item, idx)"
                            v-model="selectedPantryIngredientIds"
                            class="recipe-checkbox pantry-item-checkbox"
                        />
                        <div class="pantry-item-main">
                            <div class="pantry-item-name">{{ item.name }}</div>
                            <div
                                v-if="item.prepare"
                                class="pantry-item-prepare"
                            >
                                {{ item.prepare }}
                            </div>
                            <div class="pantry-item-meta">
                                {{ formatGroceryItemLine(item) }}
                            </div>
                        </div>
                    </label>
                </div>

                <div class="pantry-modal-actions">
                    <button class="btn-ghost btn-sm" @click="closePantryModal">
                        Cancel
                    </button>
                    <button
                        class="btn-amber btn-sm"
                        :disabled="
                            !latestList ||
                            !selectedPantryIngredientIds.length ||
                            savingCurrentList ||
                            loadingPantry
                        "
                        @click="addSelectedPantryItemsToCurrentList"
                    >
                        {{
                            savingCurrentList
                                ? "Adding..."
                                : `Add ${selectedPantryIngredientIds.length} Item${selectedPantryIngredientIds.length === 1 ? "" : "s"}`
                        }}
                    </button>
                </div>
            </div>
        </div>

        <div
            v-if="showUnvalidModal"
            class="recipe-modal-overlay"
            @click.self="showUnvalidModal = false"
        >
            <div class="recipe-modal">
                <div class="recipe-modal-header">
                    <h4>Unvalid Ingredients</h4>
                    <button
                        class="btn-ghost btn-sm"
                        @click="showUnvalidModal = false"
                    >
                        ✕
                    </button>
                </div>
                <p class="recipe-modal-hint">
                    This list contains ingredients from all recipes that are not
                    validated yet or do not have metric ingredients.
                </p>
                <ul class="unvalid-list">
                    <li
                        v-for="item in editableUnvalidIngredients"
                        :key="`${item.recipe_note_id}-${item.ingredient_id}`"
                        class="unvalid-item"
                    >
                        <div class="unvalid-top-row">
                            <div>
                                <div class="unvalid-recipe-title">
                                    {{ item.recipe_title }}
                                </div>
                                <div class="unvalid-ingredient-name">
                                    {{
                                        item.ingredient_name ||
                                        "Unnamed ingredient"
                                    }}
                                </div>
                            </div>
                            <button
                                class="btn-ghost btn-sm"
                                @click="
                                    viewRecipeFromModal(item.recipe_note_id)
                                "
                            >
                                View Recipe
                            </button>
                        </div>

                        <div class="unvalid-edit-grid">
                            <label class="unvalid-field">
                                <span>Metric Amount</span>
                                <input
                                    v-model="item.amount"
                                    class="unvalid-input"
                                />
                            </label>
                            <label class="unvalid-field">
                                <span>Metric Unit</span>
                                <select
                                    v-model="item.unit"
                                    class="unvalid-select"
                                >
                                    <option value="">—</option>
                                    <option value="mg">mg</option>
                                    <option value="g">g</option>
                                    <option value="kg">kg</option>
                                    <option value="ml">ml</option>
                                    <option value="l">l</option>
                                    <option value="pcs">pcs</option>
                                </select>
                            </label>
                            <label class="unvalid-field">
                                <span>Non-Metric Amount</span>
                                <input
                                    v-model="item.non_metric_amount"
                                    class="unvalid-input"
                                />
                            </label>
                            <label class="unvalid-field">
                                <span>Non-Metric Type</span>
                                <select
                                    v-model="item.non_metric_unit"
                                    class="unvalid-select"
                                >
                                    <option value="">—</option>
                                    <option value="teaspoon">Teaspoon</option>
                                    <option value="tablespoon">
                                        Tablespoon
                                    </option>
                                    <option value="cup">Cup</option>
                                </select>
                            </label>
                            <label
                                v-if="
                                    hasMetricValue(item) &&
                                    hasNonMetricValue(item)
                                "
                                class="unvalid-field unvalid-checkbox-field"
                            >
                                <span>Metric Validated</span>
                                <input
                                    v-model="item.metric_validated"
                                    type="checkbox"
                                    class="recipe-checkbox"
                                />
                            </label>
                        </div>

                        <div class="unvalid-values">
                            <span
                                v-if="
                                    item.non_metric_amount ||
                                    item.non_metric_unit
                                "
                            >
                                {{ item.non_metric_amount || "?" }}
                                {{ formatNonMetricUnit(item.non_metric_unit) }}
                            </span>
                            <span
                                v-if="
                                    (item.non_metric_amount ||
                                        item.non_metric_unit) &&
                                    (item.amount || item.unit)
                                "
                            >
                                →
                            </span>
                            <span>
                                {{ item.amount || "?" }} {{ item.unit || "?" }}
                            </span>
                        </div>
                        <div class="unvalid-actions-row">
                            <div class="unvalid-issue">
                                {{ formatIssueType(currentIssueType(item)) }}
                            </div>
                            <button
                                v-if="isDraftDirty(item) || isSavingDraft(item)"
                                class="btn-amber btn-sm"
                                :disabled="isSavingDraft(item)"
                                @click="saveUnvalidIngredient(item)"
                            >
                                {{ isSavingDraft(item) ? "Saving..." : "Save" }}
                            </button>
                        </div>
                    </li>
                </ul>
            </div>
        </div>
    </div>
</template>

<script setup>
import { computed, ref, watch } from "vue";
import {
    createNote,
    fetchNote,
    pluginActionV2,
    updateNote,
} from "../../api.js";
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
} from "./grocery.js";
import {
    createUnvalidIngredientDraft,
    currentIssueType,
    effectiveMetricValidated,
    formatIssueType,
    formatNonMetricUnit,
    hasMetricValue,
    hasNonMetricValue,
    isDraftDirty,
} from "./ingredientReview.js";
import {
    formatDate,
    formatRatingStars,
    normalizeRating,
    normalizeString,
    safeThumbnailSrc,
} from "./shared.js";

const props = defineProps({
    note: { type: Object, default: null },
    token: { type: String, required: true },
    editing: { type: Boolean, default: false },
    customData: { type: Object, default: null },
    uiSchema: { type: Object, default: null },
});

const emit = defineEmits(["selectNote", "update:customData"]);

const overviewData = ref(null);
const generatingList = ref(false);

const selectedRecipeIds = ref([]);
const preCookRecipeIds = ref(new Set());
const configDays = ref(8);
const configPeople = ref(1);
const expandedLists = ref(new Set());
const deletingListId = ref(null);
const printingListId = ref(null);
const printingPantry = ref(false);
const creatingPantryRecipe = ref(false);
const showUnvalidModal = ref(false);
const editableUnvalidIngredients = ref([]);
const savingIngredientIds = ref(new Set());

const editableLatestListItems = ref([]);
const savingCurrentList = ref(false);
const showPantryModal = ref(false);
const loadingPantry = ref(false);
const pantryRecipeDetail = ref(null);
const selectedPantryIngredientIds = ref([]);
const actionErrorMessage = ref("");
const actionPreviewText = ref("");

const allRecipes = computed(() => {
    const recipes = overviewData.value?.recipes;
    return Array.isArray(recipes) ? recipes : [];
});

const pantryRecipe = computed(() => {
    return allRecipes.value.find((recipe) => isPantryRecipe(recipe)) || null;
});

const selectableRecipes = computed(() => {
    return allRecipes.value.filter((recipe) => !isPantryRecipe(recipe));
});

const latestList = computed(() => {
    const lists = overviewData.value?.grocery_lists;
    return lists && lists.length > 0 ? lists[0] : null;
});

const pastLists = computed(() => {
    const lists = overviewData.value?.grocery_lists;
    return lists && lists.length > 1 ? lists.slice(1) : [];
});

const unvalidIngredients = computed(() => {
    const items = overviewData.value?.unvalid_ingredients;
    return Array.isArray(items) ? items : [];
});

const pantryIngredientRows = computed(() => {
    const rawIngredients =
        pantryRecipeDetail.value?.plugin?.config?.ingredients ||
        pantryRecipeDetail.value?.custom_data?.ingredients ||
        [];
    if (!Array.isArray(rawIngredients)) return [];
    return rawIngredients.filter((item) => normalizeString(item?.name) !== "");
});

const currentListDirty = computed(() => {
    const savedItems = latestList.value?.items || [];
    return (
        serializeGroceryItems(editableLatestListItems.value) !==
        serializeGroceryItems(savedItems)
    );
});

const groupedEditableLatestListItems = computed(() =>
    groupEditableGroceryItems(editableLatestListItems.value),
);

let hydrating = false;

function clearActionFeedback() {
    actionErrorMessage.value = "";
    actionPreviewText.value = "";
}

function isPantryRecipe(recipe) {
    return recipe?.is_pantry === true;
}

function createEmptyOverviewData() {
    return {
        recipes: [],
        grocery_lists: [],
        unvalid_ingredients: [],
    };
}

function createEmptyRecipePayload() {
    return {
        ingredients: [],
        servings: "",
        attention_time: "",
        total_time: "",
        grams_per_serving: "",
        kcal_per_serving: "",
        rating: 0,
        freezable: false,
        pre_cook_servings: "",
    };
}

function hydrateCurrentListDraft() {
    editableLatestListItems.value = cloneGroceryItems(latestList.value?.items);
}

function hydrateFromProp() {
    hydrating = true;
    clearActionFeedback();
    const cd = props.customData;
    overviewData.value =
        cd && typeof cd === "object" ? cd : createEmptyOverviewData();

    const latest =
        overviewData.value.grocery_lists && overviewData.value.grocery_lists[0]
            ? overviewData.value.grocery_lists[0]
            : null;
    const selectableRecipeIdSet = new Set(
        (overviewData.value.recipes || [])
            .filter((recipe) => !isPantryRecipe(recipe))
            .map((recipe) => recipe.note_id),
    );
    selectedRecipeIds.value = Array.isArray(latest?.recipe_ids)
        ? latest.recipe_ids.filter((id) => selectableRecipeIdSet.has(id))
        : [];
    configDays.value = latest?.num_days || 8;
    configPeople.value = latest?.num_people || 1;
    preCookRecipeIds.value = new Set();
    editableUnvalidIngredients.value = unvalidIngredients.value.map(
        createUnvalidIngredientDraft,
    );
    pantryRecipeDetail.value = null;
    selectedPantryIngredientIds.value = [];
    showPantryModal.value = false;
    showUnvalidModal.value = false;
    hydrateCurrentListDraft();
    hydrating = false;
}

watch(() => props.note?.id, hydrateFromProp, { immediate: true });

watch(
    () => props.customData,
    (cd) => {
        if (hydrating) return;
        if (
            cd &&
            (!overviewData.value ||
                !overviewData.value.recipes ||
                overviewData.value.recipes.length === 0)
        ) {
            hydrateFromProp();
        }
    },
);

watch(
    () =>
        `${latestList.value?.id || 0}:${serializeGroceryItems(latestList.value?.items || [])}`,
    () => {
        hydrateCurrentListDraft();
    },
    { immediate: true },
);

watch(
    () => pantryRecipe.value?.note_id || 0,
    (nextPantryID) => {
        if (!nextPantryID) {
            pantryRecipeDetail.value = null;
            selectedPantryIngredientIds.value = [];
            showPantryModal.value = false;
            return;
        }
        if (pantryRecipeDetail.value?.id !== nextPantryID) {
            pantryRecipeDetail.value = null;
            selectedPantryIngredientIds.value = [];
        }
    },
);

function replaceGroceryListInState(updatedList) {
    const groceryLists = Array.isArray(overviewData.value?.grocery_lists)
        ? overviewData.value.grocery_lists
        : [];
    overviewData.value = {
        ...overviewData.value,
        grocery_lists: groceryLists.map((list) =>
            list.id === updatedList.id ? updatedList : list,
        ),
    };
}

async function refreshOverviewData() {
    const refreshed = await fetchNote(props.token, props.note.id);
    overviewData.value = {
        recipes: refreshed.plugin?.view?.recipes || [],
        grocery_lists: refreshed.plugin?.view?.grocery_lists || [],
        unvalid_ingredients: refreshed.plugin?.view?.unvalid_ingredients || [],
    };
    editableUnvalidIngredients.value = unvalidIngredients.value.map(
        createUnvalidIngredientDraft,
    );
    if (editableUnvalidIngredients.value.length === 0) {
        showUnvalidModal.value = false;
    }
}

function togglePreCookRecipe(recipeID) {
    const next = new Set(preCookRecipeIds.value);
    if (next.has(recipeID)) {
        next.delete(recipeID);
    } else {
        next.add(recipeID);
    }
    preCookRecipeIds.value = next;
}

async function generateGroceryList() {
    clearActionFeedback();
    generatingList.value = true;
    try {
        const result = await pluginActionV2(
            props.token,
            props.note.id,
            "generate_grocery_list",
            {
                recipe_ids: selectedRecipeIds.value,
                pre_cook_recipe_ids: [...preCookRecipeIds.value],
                num_days: configDays.value,
                num_people: configPeople.value,
            },
        );
        const gl = result.grocery_list;
        overviewData.value = {
            ...overviewData.value,
            grocery_lists: [gl, ...(overviewData.value.grocery_lists || [])],
        };
        preCookRecipeIds.value = new Set();
        hydrateCurrentListDraft();
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to generate grocery list.";
        console.error("generate grocery list:", e);
    } finally {
        generatingList.value = false;
    }
}

async function saveCurrentGroceryList(itemsOverride = null) {
    if (!latestList.value) return null;

    clearActionFeedback();
    savingCurrentList.value = true;
    try {
        const sanitizedItems = sanitizeGroceryItemsForSave(
            itemsOverride ?? editableLatestListItems.value,
        );
        const result = await pluginActionV2(
            props.token,
            props.note.id,
            "update_grocery_list",
            {
                list_id: latestList.value.id,
                items: sanitizedItems,
            },
        );
        const updatedList = result?.grocery_list;
        if (updatedList) {
            replaceGroceryListInState(updatedList);
            hydrateCurrentListDraft();
        }
        return updatedList || null;
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to save grocery list changes.";
        console.error("save grocery list:", e);
        return null;
    } finally {
        savingCurrentList.value = false;
    }
}

function addCurrentListItem() {
    editableLatestListItems.value = [
        ...editableLatestListItems.value,
        createEmptyGroceryItem(),
    ];
}

function removeCurrentListItem(index) {
    editableLatestListItems.value = editableLatestListItems.value.filter(
        (_item, itemIndex) => itemIndex !== index,
    );
}

async function deleteGroceryList(listId) {
    if (!confirm("Delete this grocery list?")) return;
    clearActionFeedback();
    deletingListId.value = listId;
    try {
        await pluginActionV2(
            props.token,
            props.note.id,
            "delete_grocery_list",
            {
                list_id: listId,
            },
        );
        overviewData.value = {
            ...overviewData.value,
            grocery_lists:
                overviewData.value.grocery_lists?.filter(
                    (gl) => gl.id !== listId,
                ) || [],
        };
        expandedLists.value.delete(listId);
        if (latestList.value?.id === listId) {
            hydrateCurrentListDraft();
        }
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to delete grocery list.";
        console.error("delete grocery list:", e);
    } finally {
        deletingListId.value = null;
    }
}

async function printGroceryList(listId) {
    clearActionFeedback();
    if (latestList.value?.id === listId && currentListDirty.value) {
        const saved = await saveCurrentGroceryList();
        if (!saved) return;
    }

    printingListId.value = listId;
    try {
        const result = await pluginActionV2(
            props.token,
            props.note.id,
            "print_grocery_list",
            {
                list_id: listId,
            },
        );
        if (result?.preview) {
            actionPreviewText.value = result.preview;
            actionErrorMessage.value = result.error || "Printer not available";
        }
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to print grocery list.";
        console.error("print grocery list:", e);
    } finally {
        printingListId.value = null;
    }
}

async function createPantryStaplesRecipe() {
    clearActionFeedback();
    creatingPantryRecipe.value = true;
    try {
        const created = await createNote(
            props.token,
            "Pantry Staples",
            [
                "Use this recipe as a pantry checklist.",
                "",
                "- Add one ingredient per staple you want to keep stocked.",
                "- Use Recipe Overview to add missing staples to the current grocery list.",
            ].join("\n"),
            props.note?.parent_id ?? null,
            "recipe",
            createEmptyRecipePayload(),
            ["pantry"],
        );
        pantryRecipeDetail.value = created;
        await refreshOverviewData();
        emit("selectNote", created.id);
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to create Pantry Staples recipe.";
        console.error("create pantry recipe:", e);
    } finally {
        creatingPantryRecipe.value = false;
    }
}

async function ensurePantryRecipeLoaded() {
    if (!pantryRecipe.value?.note_id) return null;
    if (pantryRecipeDetail.value?.id === pantryRecipe.value.note_id) {
        return pantryRecipeDetail.value;
    }

    loadingPantry.value = true;
    try {
        pantryRecipeDetail.value = await fetchNote(
            props.token,
            pantryRecipe.value.note_id,
        );
        return pantryRecipeDetail.value;
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to load Pantry Staples recipe.";
        console.error("load pantry recipe:", e);
        return null;
    } finally {
        loadingPantry.value = false;
    }
}

async function openPantryModal() {
    clearActionFeedback();
    showPantryModal.value = true;
    selectedPantryIngredientIds.value = [];
    await ensurePantryRecipeLoaded();
}

function closePantryModal() {
    showPantryModal.value = false;
    selectedPantryIngredientIds.value = [];
}

async function addSelectedPantryItemsToCurrentList() {
    if (!latestList.value) return;

    const pantryNote = await ensurePantryRecipeLoaded();
    if (!pantryNote) return;

    const selectedSet = new Set(selectedPantryIngredientIds.value);
    const selectedItems = pantryIngredientRows.value
        .filter((item, index) =>
            selectedSet.has(pantryIngredientSelectionKey(item, index)),
        )
        .map((item) => effectivePantryGroceryItem(item));

    if (selectedItems.length === 0) return;

    const mergedItems = mergeGroceryItems(
        editableLatestListItems.value,
        selectedItems,
    );
    const saved = await saveCurrentGroceryList(mergedItems);
    if (saved) {
        closePantryModal();
    }
}

async function printPantryStaples() {
    if (!pantryRecipe.value?.note_id) return;

    clearActionFeedback();
    printingPantry.value = true;
    try {
        const result = await pluginActionV2(
            props.token,
            pantryRecipe.value.note_id,
            "print_recipe",
            {},
        );
        if (result?.preview) {
            actionPreviewText.value = result.preview;
            actionErrorMessage.value = result.error || "Printer not available";
        }
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to print Pantry Staples.";
        console.error("print pantry staples:", e);
    } finally {
        printingPantry.value = false;
    }
}

function togglePastList(listId) {
    const next = new Set(expandedLists.value);
    if (next.has(listId)) {
        next.delete(listId);
    } else {
        next.add(listId);
    }
    expandedLists.value = next;
}

function isSavingDraft(draft) {
    return savingIngredientIds.value.has(draft.ingredient_id);
}

async function saveUnvalidIngredient(draft) {
    const nextSaving = new Set(savingIngredientIds.value);
    nextSaving.add(draft.ingredient_id);
    savingIngredientIds.value = nextSaving;
    try {
        const recipeNote = await fetchNote(props.token, draft.recipe_note_id);
        const customData = JSON.parse(
            JSON.stringify(
                recipeNote.plugin?.config || recipeNote.custom_data || {},
            ),
        );
        const ingredients = Array.isArray(customData.ingredients)
            ? customData.ingredients
            : [];
        const updatedIngredients = ingredients.map((ingredient) => {
            if (ingredient.id !== draft.ingredient_id) return ingredient;
            return {
                ...ingredient,
                amount: normalizeString(draft.amount),
                unit: normalizeString(draft.unit),
                non_metric_amount: normalizeString(draft.non_metric_amount),
                non_metric_unit: normalizeString(draft.non_metric_unit),
                metric_validated: effectiveMetricValidated(draft),
            };
        });

        await updateNote(
            props.token,
            recipeNote.id,
            recipeNote.title || "",
            recipeNote.body || "",
            recipeNote.parent_id,
            recipeNote.type || "recipe",
            {
                ...customData,
                ingredients: updatedIngredients,
            },
            recipeNote.tags || [],
        );

        await refreshOverviewData();
    } catch (e) {
        actionErrorMessage.value =
            (e && e.message) || "Failed to save ingredient changes.";
        console.error("save unvalid ingredient:", e);
    } finally {
        const next = new Set(savingIngredientIds.value);
        next.delete(draft.ingredient_id);
        savingIngredientIds.value = next;
    }
}

function viewRecipeFromModal(recipeNoteId) {
    showUnvalidModal.value = false;
    emit("selectNote", recipeNoteId);
}
</script>

<style scoped src="./RecipeOverviewNoteType.css"></style>
