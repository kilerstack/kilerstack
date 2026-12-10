import 'auth_client.dart';
import 'models.dart';

/// The secret of a TOTP factor, shown once after `enroll`.
class TotpEnrollment {
  const TotpEnrollment(
      {required this.qrCode, required this.secret, required this.uri});

  /// An SVG image (data URL) of the QR code.
  final String qrCode;
  final String secret;
  final String uri;
}

class MfaEnrollResponse {
  const MfaEnrollResponse(
      {required this.id, required this.type, this.friendlyName, this.totp});

  final String id;
  final String type;
  final String? friendlyName;
  final TotpEnrollment? totp;
}

class MfaChallengeResponse {
  const MfaChallengeResponse({required this.id, required this.expiresAt});

  final String id;
  final int expiresAt;
}

class MfaAssuranceLevels {
  const MfaAssuranceLevels(
      {this.currentLevel,
      this.nextLevel,
      this.currentAuthenticationMethods = const []});

  /// `aal1` or `aal2`, read from the access token.
  final String? currentLevel;
  final String? nextLevel;
  final List<Map<String, dynamic>> currentAuthenticationMethods;
}

/// Multi-factor authentication with an authenticator app (TOTP).
class MfaClient {
  MfaClient(this._auth);

  final AuthClient _auth;

  /// Start a TOTP factor. Show `totp.qrCode` or `totp.secret` to the user, then call [challengeAndVerify].
  Future<MfaEnrollResponse> enroll(
      {String? friendlyName, String? issuer}) async {
    final res = await _auth.fetch('POST', '/factors', body: {
      'factor_type': 'totp',
      if (friendlyName != null) 'friendly_name': friendlyName,
      if (issuer != null) 'issuer': issuer,
    }) as Map;
    final totp = res['totp'] as Map?;
    return MfaEnrollResponse(
      id: res['id'] as String,
      type: res['type'] as String? ?? 'totp',
      friendlyName: res['friendly_name'] as String?,
      totp: totp == null
          ? null
          : TotpEnrollment(
              qrCode: totp['qr_code'] as String? ?? '',
              secret: totp['secret'] as String? ?? '',
              uri: totp['uri'] as String? ?? ''),
    );
  }

  /// Ask for a challenge of a factor.
  Future<MfaChallengeResponse> challenge(String factorId) async {
    final res =
        await _auth.fetch('POST', '/factors/$factorId/challenge') as Map;
    return MfaChallengeResponse(
        id: res['id'] as String,
        expiresAt: (res['expires_at'] as num?)?.toInt() ?? 0);
  }

  /// Answer a challenge with the code of the app. The session upgrades to `aal2`.
  Future<AuthResponse> verify(
      {required String factorId,
      required String challengeId,
      required String code}) async {
    final res = await _auth.fetch('POST', '/factors/$factorId/verify',
        body: {'challenge_id': challengeId, 'code': code}) as Map;
    final session = await _auth.adoptSession(res.cast<String, dynamic>());
    return AuthResponse(user: session.user, session: session);
  }

  /// [challenge] and [verify] in one call.
  Future<AuthResponse> challengeAndVerify(
      {required String factorId, required String code}) async {
    final c = await challenge(factorId);
    return verify(factorId: factorId, challengeId: c.id, code: code);
  }

  /// Remove a factor.
  Future<void> unenroll(String factorId) async {
    await _auth.fetch('DELETE', '/factors/$factorId');
  }

  /// The factors of the signed-in user.
  Future<List<Map<String, dynamic>>> listFactors() async =>
      (await _auth.getUser()).factors;

  /// The level of the current token and the level the user can reach.
  MfaAssuranceLevels getAuthenticatorAssuranceLevel() {
    final s = _auth.currentSession;
    if (s == null) return const MfaAssuranceLevels();
    final claims = jwtClaims(s.accessToken) ?? const {};
    final current = claims['aal'] as String?;
    final verified = s.user.factors.any((f) => f['status'] == 'verified');
    return MfaAssuranceLevels(
      currentLevel: current,
      nextLevel: verified ? 'aal2' : (current ?? 'aal1'),
      currentAuthenticationMethods: (claims['amr'] as List?)
              ?.map((e) => (e as Map).cast<String, dynamic>())
              .toList() ??
          const [],
    );
  }
}
