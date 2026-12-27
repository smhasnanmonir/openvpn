package com.smhasnan.openvpn.ui.theme

import android.app.Activity
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.SideEffect
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalView
import androidx.core.view.WindowCompat
import com.smhasnan.openvpn.settings.ThemeMode

/**
 * Light theme: a soft grey canvas, white cards with hairline borders and a
 * single blue accent. Deliberately restrained so native Material controls
 * (switches, fields, dialogs) look like the rest of Android.
 */
private val LightColors = lightColorScheme(
    primary = LightAccent,
    onPrimary = Color.White,
    primaryContainer = LightAccentSoft,
    onPrimaryContainer = LightAccentInk,
    secondary = Color(0xFF475467),
    onSecondary = Color.White,
    secondaryContainer = LightSurfaceMuted,
    onSecondaryContainer = LightText,
    tertiary = Color(0xFF0F766E),
    onTertiary = Color.White,
    tertiaryContainer = Color(0xFFE0F2EF),
    onTertiaryContainer = Color(0xFF123A35),
    background = LightBackground,
    onBackground = LightText,
    surface = LightSurface,
    onSurface = LightText,
    surfaceVariant = LightSurfaceMuted,
    onSurfaceVariant = LightTextMuted,
    surfaceTint = LightAccent,
    surfaceContainerLowest = Color(0xFFFFFFFF),
    surfaceContainerLow = Color(0xFFFAFBFC),
    surfaceContainer = LightSurfaceMuted,
    surfaceContainerHigh = LightSurfaceHigh,
    surfaceContainerHighest = Color(0xFFE1E5EB),
    outline = LightLineStrong,
    outlineVariant = LightLine,
    error = StatusRed,
    onError = Color.White,
    errorContainer = Color(0xFFFEE4E2),
    onErrorContainer = Color(0xFF7A1B12),
    inverseSurface = LightText,
    inverseOnSurface = LightBackground,
    inversePrimary = DarkAccent,
    scrim = Color.Black,
)

/**
 * Dark theme: near-black canvas, charcoal cards and a soft blue accent.
 */
private val DarkColors = darkColorScheme(
    primary = DarkAccent,
    onPrimary = Color(0xFF0A1A3B),
    primaryContainer = DarkAccentSoft,
    onPrimaryContainer = DarkAccentInk,
    secondary = Color(0xFFA7B2C2),
    onSecondary = Color(0xFF1A2230),
    secondaryContainer = DarkSurfaceMuted,
    onSecondaryContainer = DarkText,
    tertiary = Color(0xFF6CCFC3),
    onTertiary = Color(0xFF062622),
    tertiaryContainer = Color(0xFF16413C),
    onTertiaryContainer = Color(0xFFD3F4EF),
    background = DarkBackground,
    onBackground = DarkText,
    surface = DarkSurface,
    onSurface = DarkText,
    surfaceVariant = DarkSurfaceMuted,
    onSurfaceVariant = DarkTextMuted,
    surfaceTint = DarkAccent,
    surfaceContainerLowest = Color(0xFF090D12),
    surfaceContainerLow = Color(0xFF121820),
    surfaceContainer = DarkSurfaceMuted,
    surfaceContainerHigh = DarkSurfaceHigh,
    surfaceContainerHighest = Color(0xFF2A3544),
    outline = Color(0xFF556274),
    outlineVariant = DarkLine,
    error = StatusRedLight,
    onError = Color(0xFF5A130D),
    errorContainer = Color(0xFF4B1C18),
    onErrorContainer = Color(0xFFFFD9D4),
    inverseSurface = DarkText,
    inverseOnSurface = DarkBackground,
    inversePrimary = LightAccent,
    scrim = Color.Black,
)

@Composable
fun OpenVpnTheme(
    themeMode: ThemeMode = ThemeMode.SYSTEM,
    content: @Composable () -> Unit,
) {
    val dark = when (themeMode) {
        ThemeMode.SYSTEM -> isSystemInDarkTheme()
        ThemeMode.LIGHT -> false
        ThemeMode.DARK -> true
    }
    val colorScheme = if (dark) DarkColors else LightColors
    val view = LocalView.current
    if (!view.isInEditMode) {
        SideEffect {
            val activity = view.context as? Activity ?: return@SideEffect
            val controller = WindowCompat.getInsetsController(activity.window, view)
            controller.isAppearanceLightStatusBars = !dark
            controller.isAppearanceLightNavigationBars = !dark
        }
    }
    MaterialTheme(
        colorScheme = colorScheme,
        typography = AppTypography,
        shapes = AppShapes,
        content = content,
    )
}
