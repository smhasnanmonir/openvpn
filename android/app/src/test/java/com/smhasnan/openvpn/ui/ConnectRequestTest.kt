package com.smhasnan.openvpn.ui

import com.smhasnan.openvpn.config.ProfileCredentials
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ConnectRequestTest {
    @Test
    fun freshRequestIsNotExpired() {
        val created = 1_000L
        val request = ConnectRequest(
            profileId = "profile",
            credentials = ProfileCredentials(username = "u"),
            createdAtMillis = created,
        )
        assertFalse(request.isExpired(created))
        assertFalse(request.isExpired(created + ConnectRequest.CONNECT_REQUEST_TTL_MS))
    }

    @Test
    fun requestOlderThanTtlIsExpired() {
        val created = 1_000L
        val request = ConnectRequest(
            profileId = "profile",
            credentials = ProfileCredentials(),
            createdAtMillis = created,
        )
        assertTrue(request.isExpired(created + ConnectRequest.CONNECT_REQUEST_TTL_MS + 1L))
    }

    @Test
    fun defaultTimestampIsNow() {
        val before = System.currentTimeMillis()
        val request = ConnectRequest("profile", ProfileCredentials())
        val after = System.currentTimeMillis()
        assertTrue(request.createdAtMillis in before..after)
        assertFalse(request.isExpired(nowMillis = before))
    }
}
