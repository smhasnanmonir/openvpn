package com.smhasnan.openvpn.ui.theme

import androidx.compose.ui.unit.dp

/**
 * Shared layout constants. Screens use these instead of ad-hoc padding values so
 * the vertical rhythm and corner radii stay consistent.
 */
object Dimens {
    /** Horizontal screen gutter. */
    val ScreenPadding = 20.dp

    /** Padding inside a [com.smhasnan.openvpn.ui.components.SectionCard]. */
    val CardPadding = 16.dp

    /** Gap between major sections on a scrolling screen. */
    val SectionGap = 24.dp

    /** Gap between cards inside one section. */
    val CardGap = 10.dp

    /** Corner radius for cards, sheets and dialogs. */
    val CardRadius = 16.dp

    /** Corner radius for buttons and fields. */
    val ControlRadius = 12.dp

    /** Standard height for primary actions. */
    val PrimaryActionHeight = 52.dp
}
